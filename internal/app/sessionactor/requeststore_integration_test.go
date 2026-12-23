//go:build integration

// This file proves the session actor's half of technical plan §52.4's
// stored request end to end, through the real actor and the real store:
// the decision at dispatch and the prompt's requestStore, the
// request_segment events consumed outside the session's events, and each
// step's layout recorded with its manifest.
//
// No agent produces segments yet (pi's half follows), so these tests stand
// in for pi's adapter: standInSegments cuts a request at its spans with
// decisiontrace.Cut, the domain's own cut, and sends each segment the
// turn has not sent as request_segment chunks of at most
// platform.MaxRequestSegmentChunkBytes, before the step_manifest whose
// requestParts lay the request out -- the order and the frames the
// adapter is held to.
package sessionactor

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/requeststore"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	appRepo = `{"name":"app","url":"https://github.com/acme/app.git","branch":null}`
	libRepo = `{"name":"lib","url":"https://github.com/acme/lib.git","branch":null}`
)

// requestStoreForTest is a request store on pool, with a trace key when
// withKey, and the keyer the actor keys manifests with.
func requestStoreForTest(t *testing.T, pool *pgxpool.Pool, withKey bool) (*requeststore.Service, *decisiontrace.Keyer) {
	t.Helper()
	var (
		keyer  *decisiontrace.Keyer
		sealer *requeststore.Sealer
	)
	if withKey {
		var err error
		if keyer, err = decisiontrace.NewKeyer(bytes.Repeat([]byte("k"), decisiontrace.KeyBytes)); err != nil {
			t.Fatalf("NewKeyer: %v", err)
		}
		if sealer, err = requeststore.NewSealer(keyer, rand.Reader); err != nil {
			t.Fatalf("NewSealer: %v", err)
		}
	}
	svc := requeststore.New(pool, narvipg.NewRequestStore(pool), narvipg.NewAuditLogStore(pool), sealer, platform.DefaultTimeouts(), time.Now)
	return svc, keyer
}

func setRequestStore(ctx context.Context, t *testing.T, svc *requeststore.Service, repo string, on bool) {
	t.Helper()
	if _, err := svc.SetEnabled(ctx, pgtype.UUID{}, repo, on); err != nil {
		t.Fatalf("SetEnabled(%s, %v): %v", repo, on, err)
	}
}

func createSessionWithRepos(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repos string) pgtype.UUID {
	t.Helper()
	created, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{
		SpawnSource: sqlcgen.SessionSpawnSourceWeb, Repos: []byte(repos),
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return created.ID
}

// TestDispatch_AsksForRequestsOnlyWhenEveryRepositoryIsOn proves §52.4's
// decision at dispatch through the real dispatch path: a turn's prompt
// carries requestStore only when every repository of its session has the
// store on and the deployment has a key, and the turn records the
// decision then. Every other prompt is the one an actor with no store at
// all sends, byte for byte but for its fresh messageId, and nothing is
// written on the turn's row for it.
func TestDispatch_AsksForRequestsOnlyWhenEveryRepositoryIsOn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		repos string
		on    []string
		key   bool
		wired bool
		want  bool
	}{
		{"an actor with no store", "[" + appRepo + "]", []string{"acme/app"}, true, false, false},
		{"a deployment with no key", "[" + appRepo + "]", nil, false, true, false},
		{"the repository off", "[" + appRepo + "]", nil, true, true, false},
		{"one of two repositories off", "[" + appRepo + "," + libRepo + "]", []string{"acme/app"}, true, true, false},
		{"a session with no repository", "[]", nil, true, true, false},
		{"a repository that cannot be named", `[{"name":"app","url":"https://example.invalid/acme/app.git","branch":null}]`, nil, true, true, false},
		{"every repository on", "[" + appRepo + "," + libRepo + "]", []string{"acme/app", "acme/lib"}, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := newTestPool(t)
			svc, keyer := requestStoreForTest(t, pool, tc.key)
			if len(tc.on) > 0 {
				keyed, _ := requestStoreForTest(t, pool, true)
				for _, repo := range tc.on {
					setRequestStore(ctx, t, keyed, repo, true)
				}
			}
			sessionID := createSessionWithRepos(ctx, t, pool, tc.repos)
			turnStore := narvipg.NewTurnStore(pool)
			created := createPendingTurn(ctx, t, turnStore, sessionID, "do the thing")
			sandboxStore := narvipg.NewSandboxStore(pool)
			if _, err := sandboxStore.Create(ctx, sessionID); err != nil {
				t.Fatalf("create sandbox: %v", err)
			}
			if _, err := sandboxStore.UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: sessionID, Status: sqlcgen.SandboxStatusReady}); err != nil {
				t.Fatalf("move sandbox to ready: %v", err)
			}
			markRepoHooksCapable(ctx, t, pool, sessionID)

			opts := RegistryOptions{TraceKeyer: keyer}
			if tc.wired {
				opts.RequestStore = svc
			}
			commander := &fakeSendCommander{}
			r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, commander, nil, "http://localhost:8080", nil, nil, "", nil, false, opts)
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			t.Cleanup(func() { _ = r.Shutdown() })
			a, err := r.GetOrSpawn(ctx, sessionID)
			if err != nil {
				t.Fatalf("GetOrSpawn: %v", err)
			}
			sendEnsureDispatched(ctx, t, a)
			waitUntil(t, 10*time.Second, func() bool { return commander.callCount() == 1 })

			payload := commander.lastPayload()
			var prompt sandboxws.Prompt
			if err := json.Unmarshal(payload, &prompt); err != nil {
				t.Fatalf("decode the prompt: %v", err)
			}
			asked := prompt.RequestStore != nil && *prompt.RequestStore
			if asked != tc.want {
				t.Fatalf("the prompt asks for the turn's requests: %v, want %v (%s)", asked, tc.want, payload)
			}
			turn, err := turnStore.Get(ctx, created.ID)
			if err != nil {
				t.Fatalf("read the turn: %v", err)
			}
			if turn.RequestStore != tc.want || (turn.RequestStoreRepos != nil) != tc.want {
				t.Fatalf("the turn records request_store %v, repos %v; want the decision %v recorded only when it stores",
					turn.RequestStore, turn.RequestStoreRepos, tc.want)
			}
			if !tc.want {
				// The prompt is what a dispatch with no store sends.
				expected, err := BuildPromptPayload(sessionID.String(), mustSession(ctx, t, pool, sessionID), mustSandbox(ctx, t, pool, sessionID), turn, prompt.MessageId, false)
				if err != nil {
					t.Fatalf("BuildPromptPayload: %v", err)
				}
				if !bytes.Equal(payload, expected) {
					t.Fatalf("the prompt of a turn that does not store is not the one built for it:\n sent  %s\n built %s", payload, expected)
				}
			} else if !slicesEqual(turn.RequestStoreRepos, []string{"acme/app", "acme/lib"}) {
				t.Fatalf("the decision recorded the repositories %v", turn.RequestStoreRepos)
			}
		})
	}
}

func mustSession(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) sqlcgen.Session {
	t.Helper()
	s, err := narvipg.NewSessionStore(pool).Get(ctx, id)
	if err != nil {
		t.Fatalf("read the session: %v", err)
	}
	return s
}

func mustSandbox(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) sqlcgen.Sandbox {
	t.Helper()
	s, err := narvipg.NewSandboxStore(pool).Get(ctx, id)
	if err != nil {
		t.Fatalf("read the sandbox: %v", err)
	}
	return s
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// transportRig is a session on acme/app with a sandbox at gen 1 and a
// processing turn sent under promptID, its actor holding store.
type transportRig struct {
	pool      *pgxpool.Pool
	store     *requeststore.Service
	sessionID pgtype.UUID
	turnID    pgtype.UUID
	promptID  string
	actor     *Actor
}

// newTransportRig builds the rig; when storing, the repository is on and
// the turn decided to store, as its dispatch would have; wired false
// builds an actor with no store. edits change the actor's timeouts.
func newTransportRig(ctx context.Context, t *testing.T, storing, wired bool, edits ...func(*platform.Timeouts)) *transportRig {
	t.Helper()
	return newTransportRigOn(ctx, t, newTestPool(t), storing, wired, edits...)
}

// newTransportRigOn is newTransportRig on pool.
func newTransportRigOn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, storing, wired bool, edits ...func(*platform.Timeouts)) *transportRig {
	t.Helper()
	timeouts := platform.DefaultTimeouts()
	for _, edit := range edits {
		edit(&timeouts)
	}
	store, keyer := requestStoreForTest(t, pool, true)
	rig := &transportRig{pool: pool, store: store, promptID: uuid.NewString()}
	rig.sessionID = createSessionWithRepos(ctx, t, pool, "["+appRepo+"]")
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, rig.sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	turn := createProcessingTurn(ctx, t, narvipg.NewTurnStore(pool), rig.sessionID)
	rig.turnID = turn.ID
	if _, err := pool.Exec(ctx, `UPDATE turns SET dispatched_message_id = $2 WHERE id = $1`, turn.ID, rig.promptID); err != nil {
		t.Fatalf("stamp the turn's prompt: %v", err)
	}
	if storing {
		setRequestStore(ctx, t, store, "acme/app", true)
		if stores, err := store.DecideTurn(ctx, turn.ID, []string{"acme/app"}); err != nil || !stores {
			t.Fatalf("DecideTurn = %v, %v; want a storing turn", stores, err)
		}
	}
	opts := RegistryOptions{TraceKeyer: keyer}
	if wired {
		opts.RequestStore = store
	}
	r, err := NewRegistry(ctx, pool, timeouts, nil, nil, nil, "", nil, nil, "", nil, false, opts)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	if rig.actor, err = r.GetOrSpawn(ctx, rig.sessionID); err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return rig
}

// send hands evt to the actor and waits until it has finished with it: the
// event's reply comes before its writes to the store, so a stale-gen
// heartbeat, which the actor reads only once it is done with every event
// before it, is sent behind it.
func (r *transportRig) send(ctx context.Context, t *testing.T, gen int, evt any) SandboxEventOutcome {
	t.Helper()
	raw, err := json.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var env struct {
		Type      string `json:"type"`
		MessageID string `json:"messageId"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("envelope: %v", err)
	}
	out := sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{Type: env.Type, Gen: gen, MessageID: env.MessageID, Raw: raw})
	sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{Type: "heartbeat", Gen: 1 << 20, MessageID: uuid.NewString(),
		Raw: json.RawMessage(`{"type":"heartbeat"}`)})
	return out
}

func (r *transportRig) count(ctx context.Context, t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// standInSegments is what pi's adapter sends for segments: each one the
// turn has not sent, in chunks of at most platform.
// MaxRequestSegmentChunkBytes, under promptID.
func standInSegments(sessionID, promptID string, segments []decisiontrace.RequestSegment) []sandboxws.RequestSegment {
	var out []sandboxws.RequestSegment
	for _, seg := range segments {
		chunks := (len(seg.Data) + platform.MaxRequestSegmentChunkBytes - 1) / platform.MaxRequestSegmentChunkBytes
		for i := range chunks {
			end := min((i+1)*platform.MaxRequestSegmentChunkBytes, len(seg.Data))
			id := promptID + ":" + seg.SHA256 + ":" + strconv.Itoa(i)
			ackID := "request_segment:" + id
			out = append(out, sandboxws.RequestSegment{
				Type: "request_segment", MessageId: id, AckId: &ackID,
				SessionId: sessionID, Gen: 1, PromptMessageId: promptID, Sha256: seg.SHA256, Chunk: i, Chunks: chunks,
				Data: base64.StdEncoding.EncodeToString(seg.Data[i*platform.MaxRequestSegmentChunkBytes : end]),
			})
		}
	}
	return out
}

// inOneEvent is what events carry in a single one, the first's ids its own,
// as the agent groups them.
func inOneEvent(events []sandboxws.RequestSegment) sandboxws.RequestSegment {
	one := events[0]
	for _, e := range events[1:] {
		one.More = append(one.More, sandboxws.RequestSegmentChunk{Sha256: e.Sha256, Chunk: e.Chunk, Chunks: e.Chunks, Data: e.Data})
	}
	return one
}

// standInManifest is the step_manifest pi's adapter sends after a step of
// a storing turn: its usual fields, and its request's layout.
func standInManifest(t *testing.T, sessionID, stepID string, layout decisiontrace.RequestLayout) sandboxws.StepManifest {
	t.Helper()
	raw, _ := stepManifestRaw(t, sessionID, 1, stepID, func(m *sandboxws.StepManifest) {
		sha, size := layout.SHA256, int(layout.Bytes)
		m.PayloadSha256, m.PayloadBytes = &sha, &size
		for _, p := range layout.Parts {
			part := sandboxws.RequestPart{Sha256: p.SHA256, Bytes: int(p.Bytes), Kind: p.Kind}
			if p.Ref != "" {
				ref := p.Ref
				part.Ref = &ref
			}
			m.RequestParts = append(m.RequestParts, part)
		}
	})
	var m sandboxws.StepManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}
	return m
}

// plantedRequest is a provider request whose tool result is one segment
// past a chunk's bound, so it travels in two chunks, and whose text holds
// a marker no stored row may carry in clear.
const requestMarker = "PLANTED-REQUEST-TEXT-41c9"

func plantedRequest() ([]byte, []decisiontrace.RequestSpan) {
	var b bytes.Buffer
	b.WriteString(`{"model":"m","system":"`)
	sysStart := int64(b.Len())
	b.WriteString("you are an agent " + requestMarker)
	sysEnd := int64(b.Len())
	b.WriteString(`","messages":[{"role":"user","content":"`)
	userStart := int64(b.Len())
	b.WriteString("fix the build " + requestMarker)
	userEnd := int64(b.Len())
	b.WriteString(`"},{"role":"tool","content":"`)
	toolStart := int64(b.Len())
	b.WriteString(strings.Repeat("x", platform.MaxRequestSegmentChunkBytes+1000))
	toolEnd := int64(b.Len())
	b.WriteString(`"}]}`)
	return b.Bytes(), []decisiontrace.RequestSpan{
		{Kind: "runtime_prompt", Start: sysStart, End: sysEnd},
		{Kind: "turn_prompt", Start: userStart, End: userEnd},
		{Kind: "tool_result", Ref: "call_1", Start: toolStart, End: toolEnd},
	}
}

// TestRequestStore_ThroughTheActor proves §52.4's transport end to end: a
// storing turn's segments, sent as request_segment chunks and then cited
// by the step's manifest, read back as the request's exact bytes; a
// replayed segment is stored once; a later step citing segments the turn
// already holds is stored without them being sent again; and neither
// event reaches the session's events, nor any row its text.
func TestRequestStore_ThroughTheActor(t *testing.T) {
	ctx := context.Background()
	rig := newTransportRig(ctx, t, true, true)
	sid := rig.sessionID.String()
	body, spans := plantedRequest()
	layout, segments, err := decisiontrace.Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	chunks := standInSegments(sid, rig.promptID, segments)
	if len(chunks) != len(segments)+1 {
		t.Fatalf("%d chunks for %d segments, want the tool result in two", len(chunks), len(segments))
	}
	// The tool result's first chunk is an event's whole bound; the rest
	// travel together.
	big := slices.IndexFunc(chunks, func(c sandboxws.RequestSegment) bool { return c.Chunks == 2 && c.Chunk == 0 })
	rest := slices.Delete(slices.Clone(chunks), big, big+1)
	events := []sandboxws.RequestSegment{chunks[big], inOneEvent(rest)}
	for _, c := range events {
		if out := rig.send(ctx, t, 1, c); !out.Persisted || out.AckID != *c.AckId {
			t.Fatalf("a request_segment's outcome = %+v, want consumed and acked", out)
		}
	}
	// Sent again, as the agent does when a reconnect lost the ack: stored
	// once.
	for _, c := range events {
		rig.send(ctx, t, 1, c)
	}
	held := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, rig.turnID)
	if held != len(chunks) {
		t.Fatalf("%d chunks held for %d sent twice each, want each once", held, len(chunks))
	}
	rig.send(ctx, t, 1, standInManifest(t, sid, "m1.main.1.s", layout))

	read, err := rig.store.Read(ctx, rig.sessionID, "m1.main.1.s")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if read.State != requeststore.ReadStored || !bytes.Equal(read.Body, body) {
		t.Fatalf("the step reads %s (%s), %d bytes; want stored, the request's %d bytes exactly", read.State, read.Reason, len(read.Body), len(body))
	}

	// A second step whose request repeats the first's and adds a message:
	// the adapter sends only the new segment, and the step is whole.
	second := append(append([]byte{}, body[:len(body)-2]...), []byte(`,{"role":"user","content":"and the tests"}]}`)...)
	added := int64(bytes.LastIndex(second, []byte("and the tests")))
	more := append(append([]decisiontrace.RequestSpan{}, spans...), decisiontrace.RequestSpan{
		Kind: "turn_prompt", Start: added, End: added + int64(len("and the tests")),
	})
	layout2, segments2, err := decisiontrace.Cut(second, more)
	if err != nil {
		t.Fatalf("Cut the second request: %v", err)
	}
	sent := map[string]bool{}
	for _, s := range segments {
		sent[s.SHA256] = true
	}
	var fresh []decisiontrace.RequestSegment
	for _, s := range segments2 {
		if !sent[s.SHA256] {
			fresh = append(fresh, s)
		}
	}
	if len(fresh) == 0 || len(fresh) == len(segments2) {
		t.Fatalf("%d of the second request's %d segments are new, want some and not all", len(fresh), len(segments2))
	}
	for _, c := range standInSegments(sid, rig.promptID, fresh) {
		rig.send(ctx, t, 1, c)
	}
	rig.send(ctx, t, 1, standInManifest(t, sid, "m1.main.2.s", layout2))
	read2, err := rig.store.Read(ctx, rig.sessionID, "m1.main.2.s")
	if err != nil || read2.State != requeststore.ReadStored || !bytes.Equal(read2.Body, second) {
		t.Fatalf("the second step reads %s (%s), %v; want stored, its exact bytes", read2.State, read2.Reason, err)
	}

	if n := rig.count(ctx, t, `SELECT count(*) FROM events WHERE session_id = $1 AND (type IN ('request_segment', 'step_manifest') OR payload::text LIKE '%request_segment%')`, rig.sessionID); n != 0 {
		t.Fatalf("%d events stored for the request's transport, want none", n)
	}
	if n := rig.count(ctx, t, `SELECT count(*) FROM (
		SELECT ciphertext AS b FROM turn_request_segments WHERE turn_id = $1
		UNION ALL SELECT sealed FROM turn_step_requests WHERE turn_id = $1
		UNION ALL SELECT convert_to(m::text, 'UTF8') FROM turn_step_manifests m WHERE turn_id = $1) rows
		WHERE position(convert_to($2, 'UTF8') IN b) > 0`, rig.turnID, requestMarker); n != 0 {
		t.Fatalf("%d stored rows carry the request's text in clear", n)
	}
}

// TestRequestSegment_DroppedWhenNotTheTurnsOwn proves that the transport
// stores a chunk only for the turn processing under the prompt it names,
// on a turn that stores, from the current gen, within its bounds -- and
// that an actor with no store reads nothing at all. A chunk dropped is
// acked, so the agent never sends it again, but a stale gen's, which is
// answered nothing as any stale event is.
func TestRequestSegment_DroppedWhenNotTheTurnsOwn(t *testing.T) {
	data := []byte("the system prompt " + requestMarker)
	sum := sha256.Sum256(data)
	ackID := "request_segment:x"
	chunk := func(rig *transportRig) sandboxws.RequestSegment {
		return sandboxws.RequestSegment{
			Type: "request_segment", MessageId: uuid.NewString(), AckId: &ackID, SessionId: rig.sessionID.String(), Gen: 1,
			PromptMessageId: rig.promptID, Sha256: hex.EncodeToString(sum[:]), Chunk: 0, Chunks: 1,
			Data: base64.StdEncoding.EncodeToString(data),
		}
	}
	for _, tc := range []struct {
		name           string
		storing, wired bool
		gen            int
		edit           func(*testing.T, *transportRig, *sandboxws.RequestSegment)
		want           int
	}{
		{"the turn's own chunk", true, true, 1, nil, 1},
		{"a stale gen's chunk", true, true, 2, func(_ *testing.T, _ *transportRig, e *sandboxws.RequestSegment) { e.Gen = 2 }, 0},
		{"another prompt's chunk", true, true, 1, func(_ *testing.T, _ *transportRig, e *sandboxws.RequestSegment) { e.PromptMessageId = uuid.NewString() }, 0},
		{"a turn that does not store", false, true, 1, nil, 0},
		{"an actor with no store", true, false, 1, nil, 0},
		{"data past the bound", true, true, 1, func(_ *testing.T, _ *transportRig, e *sandboxws.RequestSegment) {
			e.Data = base64.StdEncoding.EncodeToString(make([]byte, platform.MaxRequestSegmentChunkBytes+1))
		}, 0},
		{"data past the bound, one byte in more", true, true, 1, func(_ *testing.T, _ *transportRig, e *sandboxws.RequestSegment) {
			e.Data = base64.StdEncoding.EncodeToString(make([]byte, platform.MaxRequestSegmentChunkBytes))
			e.More = []sandboxws.RequestSegmentChunk{{Sha256: strings.Repeat("cd", 32), Chunks: 1, Data: "AA=="}}
		}, 0},
		{"no turn processing", true, true, 1, func(t *testing.T, r *transportRig, _ *sandboxws.RequestSegment) {
			if _, err := r.pool.Exec(context.Background(), `UPDATE turns SET status = 'completed', completed_at = now() WHERE id = $1`, r.turnID); err != nil {
				t.Fatalf("end the turn: %v", err)
			}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureDefaultLoggerJSONSync(t)
			ctx := context.Background()
			rig := newTransportRig(ctx, t, tc.storing, tc.wired)
			evt := chunk(rig)
			if tc.edit != nil {
				tc.edit(t, rig, &evt)
			}
			wantAck := ackID
			if tc.gen != 1 {
				wantAck = ""
			}
			if out := rig.send(ctx, t, tc.gen, evt); out.AckID != wantAck {
				t.Fatalf("acked %q, want %q", out.AckID, wantAck)
			}
			if n := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments`); n != tc.want {
				t.Fatalf("%d chunks held, want %d", n, tc.want)
			}
			if n := rig.count(ctx, t, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'request_segment'`, rig.sessionID); n != 0 {
				t.Fatalf("%d request_segment events stored", n)
			}
			if got := countLogLines(t, logs, "sessionactor: a request segment's chunks were not stored"); got != 0 {
				t.Fatalf("the store refused %d chunks, want the actor to drop them without asking it", got)
			}
		})
	}
}

// TestRequestStore_StepStatesThroughTheActor proves what a manifest
// records of its step's request, through the actor: a request not cut
// into spans reads not_segmented; a layout one of whose segments never
// came reads incomplete; a layout the domain refuses (a segment cited
// with two lengths) records nothing and reads not_received; and a turn
// that does not store records nothing whatever its manifest carries.
func TestRequestStore_StepStatesThroughTheActor(t *testing.T) {
	body, spans := []byte(`{"system":"rules","messages":[]}`), []decisiontrace.RequestSpan{{Kind: "runtime_prompt", Start: 11, End: 16}}
	layout, segments, err := decisiontrace.Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	twoLengths := layout
	twoLengths.Parts = append([]decisiontrace.RequestPart{}, layout.Parts...)
	twoLengths.Parts[2].SHA256 = twoLengths.Parts[0].SHA256 // the frame cited again, with another length
	for _, tc := range []struct {
		name        string
		storing     bool
		send        func(*transportRig) []any
		wantState   requeststore.ReadState
		wantReason  string
		wantStepRow bool
	}{
		{"a request not cut into spans", true, func(r *transportRig) []any {
			raw, _ := stepManifestRaw(t, r.sessionID.String(), 1, "s1", func(m *sandboxws.StepManifest) { m.Segmented = false })
			var m sandboxws.StepManifest
			_ = json.Unmarshal(raw, &m)
			return []any{m}
		}, requeststore.ReadNotStored, string(requeststore.StepNotSegmented), true},
		{"a segment that never came", true, func(r *transportRig) []any {
			return []any{standInSegments(r.sessionID.String(), r.promptID, segments[:1])[0], standInManifest(t, r.sessionID.String(), "s1", layout)}
		}, requeststore.ReadNotStored, string(requeststore.StepIncomplete), true},
		{"a segment cited with two lengths", true, func(r *transportRig) []any {
			evts := []any{}
			for _, c := range standInSegments(r.sessionID.String(), r.promptID, segments) {
				evts = append(evts, c)
			}
			return append(evts, standInManifest(t, r.sessionID.String(), "s1", twoLengths))
		}, requeststore.ReadNotStored, requeststore.ReasonNotReceived, false},
		{"a turn that does not store", false, func(r *transportRig) []any {
			evts := []any{}
			for _, c := range standInSegments(r.sessionID.String(), r.promptID, segments) {
				evts = append(evts, c)
			}
			return append(evts, standInManifest(t, r.sessionID.String(), "s1", layout))
		}, requeststore.ReadNotStored, string(requeststore.StepStoreOff), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newTransportRig(ctx, t, tc.storing, true)
			for _, evt := range tc.send(rig) {
				rig.send(ctx, t, 1, evt)
			}
			if n := rig.count(ctx, t, `SELECT count(*) FROM turn_step_manifests WHERE session_id = $1`, rig.sessionID); n != 1 {
				t.Fatalf("%d manifests recorded, want the step's", n)
			}
			if got := rig.count(ctx, t, `SELECT count(*) FROM turn_step_requests WHERE session_id = $1`, rig.sessionID) == 1; got != tc.wantStepRow {
				t.Fatalf("a step's request row recorded: %v, want %v", got, tc.wantStepRow)
			}
			read, err := rig.store.Read(ctx, rig.sessionID, "s1")
			if err != nil || read.State != tc.wantState || read.Reason != tc.wantReason {
				t.Fatalf("the step reads %s (%s), %v; want %s (%s)", read.State, read.Reason, err, tc.wantState, tc.wantReason)
			}
			if !tc.storing {
				if n := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments`); n != 0 {
					t.Fatalf("%d chunks held for a turn that does not store", n)
				}
			}
		})
	}
}

// TestRequestStore_TurnBoundThroughTheTransport proves that the turn's
// 64 MiB bound holds through the transport: a chunk past what the turn
// has left is not stored, and the step citing it reads turn_budget; and a
// layout that cites one held segment past the bound -- the repetition the
// bound on a layout's announced length exists for -- is refused, the step
// recording nothing.
func TestRequestStore_TurnBoundThroughTheTransport(t *testing.T) {
	ctx := context.Background()
	t.Run("a chunk past what the turn has left", func(t *testing.T) {
		rig := newTransportRig(ctx, t, true, true)
		body, spans := plantedRequest()
		layout, segments, err := decisiontrace.Cut(body, spans)
		if err != nil {
			t.Fatalf("Cut: %v", err)
		}
		// The turn holds all but a few bytes of its bound already.
		if _, err := rig.pool.Exec(ctx, `UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, rig.turnID, int64(platform.MaxTurnRequestStoreBytes-64)); err != nil {
			t.Fatalf("charge the turn: %v", err)
		}
		for _, c := range standInSegments(rig.sessionID.String(), rig.promptID, segments) {
			rig.send(ctx, t, 1, c)
		}
		if n := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments WHERE turn_id = $1`, rig.turnID); n != 0 {
			t.Fatalf("%d chunks stored past the turn's bound", n)
		}
		rig.send(ctx, t, 1, standInManifest(t, rig.sessionID.String(), "s1", layout))
		read, err := rig.store.Read(ctx, rig.sessionID, "s1")
		if err != nil || read.State != requeststore.ReadNotStored || read.Reason != string(requeststore.StepTurnBudget) {
			t.Fatalf("the step reads %s (%s), %v; want not_stored (turn_budget)", read.State, read.Reason, err)
		}
	})
	t.Run("one held segment cited past the bound", func(t *testing.T) {
		rig := newTransportRig(ctx, t, true, true)
		block := bytes.Repeat([]byte("y"), platform.MaxRequestSegmentChunkBytes)
		blockSum := sha256.Sum256(block)
		segs := standInSegments(rig.sessionID.String(), rig.promptID, []decisiontrace.RequestSegment{{SHA256: hex.EncodeToString(blockSum[:]), Data: block}})
		rig.send(ctx, t, 1, segs[0])
		times := decisiontrace.MaxRequestBytes/platform.MaxRequestSegmentChunkBytes + 1
		whole := sha256.New()
		layout := decisiontrace.RequestLayout{Bytes: int64(times) * int64(len(block))}
		for range times {
			whole.Write(block)
			layout.Parts = append(layout.Parts, decisiontrace.RequestPart{SHA256: hex.EncodeToString(blockSum[:]), Bytes: int64(len(block)), Kind: "tool_result"})
		}
		layout.SHA256 = hex.EncodeToString(whole.Sum(nil))
		rig.send(ctx, t, 1, standInManifest(t, rig.sessionID.String(), "s1", layout))
		if n := rig.count(ctx, t, `SELECT count(*) FROM turn_step_requests WHERE session_id = $1`, rig.sessionID); n != 0 {
			t.Fatalf("a layout announcing %d bytes was recorded", layout.Bytes)
		}
		read, err := rig.store.Read(ctx, rig.sessionID, "s1")
		if err != nil || read.State != requeststore.ReadNotStored || read.Reason != requeststore.ReasonNotReceived {
			t.Fatalf("the step reads %s (%s), %v; want not_stored (not_received)", read.State, read.Reason, err)
		}
	})
}

// sendRig is a session on acme/app with a Ready sandbox at gen 1 and one
// pending turn, its actor holding store and sending through commander.
type sendRig struct {
	pool      *pgxpool.Pool
	store     *requeststore.Service
	sessionID pgtype.UUID
	turnID    pgtype.UUID
	commander *receiptCommander
	actor     *Actor
}

func newSendRig(ctx context.Context, t *testing.T, on bool, prompt string, edits ...func(*platform.Timeouts)) *sendRig {
	t.Helper()
	timeouts := platform.DefaultTimeouts()
	for _, edit := range edits {
		edit(&timeouts)
	}
	pool := newTestPool(t)
	store, keyer := requestStoreForTest(t, pool, true)
	if on {
		setRequestStore(ctx, t, store, "acme/app", true)
	}
	rig := &sendRig{pool: pool, store: store, commander: &receiptCommander{}}
	rig.sessionID = createSessionWithRepos(ctx, t, pool, "["+appRepo+"]")
	sandboxes := narvipg.NewSandboxStore(pool)
	if _, err := sandboxes.Create(ctx, rig.sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if _, err := sandboxes.UpdateStatus(ctx, sqlcgen.UpdateSandboxStatusParams{SessionID: rig.sessionID, Status: sqlcgen.SandboxStatusReady}); err != nil {
		t.Fatalf("move sandbox to ready: %v", err)
	}
	rig.turnID = createPendingTurn(ctx, t, narvipg.NewTurnStore(pool), rig.sessionID, prompt).ID
	r, err := NewRegistry(ctx, pool, timeouts, nil, rig.commander, nil, "http://localhost:8080", nil, nil, "", nil, false,
		RegistryOptions{RequestStore: store, TraceKeyer: keyer})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	if rig.actor, err = r.GetOrSpawn(ctx, rig.sessionID); err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return rig
}

func (r *sendRig) turn(ctx context.Context, t *testing.T) sqlcgen.Turn {
	t.Helper()
	turn, err := narvipg.NewTurnStore(r.pool).Get(ctx, r.turnID)
	if err != nil {
		t.Fatalf("read the turn: %v", err)
	}
	return turn
}

func (p sentPrompt) asksRequests() bool { return p.RequestStore != nil && *p.RequestStore }

// TestPromptReceipt_ResentPromptAsksAsItsFirstSendDid proves that a prompt
// re-sent after a same-gen reconnect (technical plan §3.3's receipts) asks
// for the turn's requests exactly when its first send did, byte for byte:
// the agent may be running the first copy, so a repository turned on since
// neither asks it nor records that the turn stores.
func TestPromptReceipt_ResentPromptAsksAsItsFirstSendDid(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first bool
	}{
		{"the repository on at the first send", true},
		{"the repository turned on after the first send", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newSendRig(ctx, t, tc.first, "do the thing")
			sendAndSettle(ctx, t, rig.actor, receiptReady(1, true), 1)
			if !tc.first {
				setRequestStore(ctx, t, rig.store, "acme/app", true)
			}
			sendAndSettle(ctx, t, rig.actor, receiptReady(1, true), 1)
			prompts := rig.commander.prompts(t)
			if len(prompts) != 2 {
				t.Fatalf("%d prompts after a same-gen reconnect with no receipt stored, want 2", len(prompts))
			}
			if got := prompts[0].asksRequests(); got != tc.first {
				t.Fatalf("the first prompt asks for the turn's requests: %v, want %v", got, tc.first)
			}
			if !bytes.Equal(prompts[0].raw, prompts[1].raw) {
				t.Fatalf("the re-sent prompt differs from the first:\n%s\n%s", prompts[0].raw, prompts[1].raw)
			}
			if got := rig.turn(ctx, t).RequestStore; got != tc.first {
				t.Fatalf("the turn records that it stores: %v, want %v", got, tc.first)
			}
		})
	}
}

// TestDispatch_RequestStoreNeverFailsAPromptThatFits proves that asking for
// the turn's requests never costs the turn its prompt, at both edges of the
// frame its agent reads: the field is set when the prompt fits with it, to
// the byte, and left out when only the field would pass the bound.
func TestDispatch_RequestStoreNeverFailsAPromptThatFits(t *testing.T) {
	ctx := context.Background()
	field := len(`,"requestStore":true`)
	bound := platform.DefaultFrameReadLimitBytes // an agent that states no bound
	send := func(t *testing.T, prompt string) (*sendRig, sentPrompt) {
		t.Helper()
		rig := newSendRig(ctx, t, true, prompt)
		sendAndSettle(ctx, t, rig.actor, receiptReady(1, false), 1)
		prompts := rig.commander.prompts(t)
		if len(prompts) != 1 {
			t.Fatalf("%d prompts sent, want 1; the turn is %s", len(prompts), rig.turn(ctx, t).Status)
		}
		return rig, prompts[0]
	}
	_, probe := send(t, "x")
	if !probe.asksRequests() {
		t.Fatalf("a short prompt of a storing turn does not ask for its requests: %s", probe.raw)
	}
	overhead := len(probe.raw) - field - 1
	for _, tc := range []struct {
		name string
		size int // of the prompt's frame without the field
		asks bool
	}{
		{"fits with the field, to the byte", bound - field, true},
		{"fits only without it", bound - field + 1, false},
		{"fills the frame without it", bound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, sent := send(t, strings.Repeat("x", tc.size-overhead))
			want := tc.size
			if tc.asks {
				want += field
			}
			if sent.asksRequests() != tc.asks || len(sent.raw) != want {
				t.Fatalf("a prompt of %d bytes was sent in %d, asking for its requests: %v; want %d, %v",
					tc.size, len(sent.raw), sent.asksRequests(), want, tc.asks)
			}
			if got := rig.turn(ctx, t).Status; got != sqlcgen.TurnStatusProcessing {
				t.Fatalf("the turn is %s, want processing", got)
			}
		})
	}
}

// holdRepoSettings locks acme/app's settings, as turning its store off does
// while it deletes, until release.
func holdRepoSettings(ctx context.Context, t *testing.T, pool *pgxpool.Pool) (release func()) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM repo_settings WHERE lower(repo_full_name) = 'acme/app' FOR UPDATE`); err != nil {
		t.Fatalf("lock the settings: %v", err)
	}
	release = func() { _ = tx.Rollback(ctx) }
	t.Cleanup(release)
	return release
}

// TestDispatch_RequestStoreThatDoesNotAnswer proves that a store that does
// not answer costs a dispatch RequestStoreCallTimeout and nothing else: the
// prompt goes out while the store is still held, without the field, and the
// turn records no decision.
func TestDispatch_RequestStoreThatDoesNotAnswer(t *testing.T) {
	ctx := context.Background()
	rig := newSendRig(ctx, t, true, "do the thing", func(to *platform.Timeouts) { to.RequestStoreCallTimeout = 200 * time.Millisecond })
	release := holdRepoSettings(ctx, t, rig.pool)
	defer release()
	sendEnsureDispatched(ctx, t, rig.actor)
	waitUntil(t, 10*time.Second, func() bool { return len(rig.commander.prompts(t)) == 1 })
	if p := rig.commander.prompts(t)[0]; p.asksRequests() {
		t.Fatalf("a prompt whose decision never came asks for the turn's requests: %s", p.raw)
	}
	if turn := rig.turn(ctx, t); turn.RequestStore || turn.RequestStoreRepos != nil {
		t.Fatalf("the turn records request_store %v, repos %v; want no decision", turn.RequestStore, turn.RequestStoreRepos)
	}
}

// TestRequestStore_CallGivenUpPausesTheNext proves the bound on the store
// calls an event makes: while the store does not answer, the first chunk's
// call is given up and the next chunk's is not made, neither acked, so the
// actor goes on to the events behind them; and once the pause is over and
// the store answers, a chunk is stored again, and acked.
func TestRequestStore_CallGivenUpPausesTheNext(t *testing.T) {
	const failed = "sessionactor: storing a request segment's chunks failed"
	logs := captureDefaultLoggerJSONSync(t)
	ctx := context.Background()
	pause := 3 * time.Second
	rig := newTransportRig(ctx, t, true, true, func(to *platform.Timeouts) {
		to.RequestStoreCallTimeout, to.SandboxEventAckTimeout = time.Second, pause
	})
	chunk := func(text string) sandboxws.RequestSegment {
		sum := sha256.Sum256([]byte(text))
		return standInSegments(rig.sessionID.String(), rig.promptID, []decisiontrace.RequestSegment{{SHA256: hex.EncodeToString(sum[:]), Data: []byte(text)}})[0]
	}
	held := func() int { return rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments`) }

	release := holdRepoSettings(ctx, t, rig.pool)
	defer release()
	start := time.Now() // before the call is given up, and givenUp after
	if out := rig.send(ctx, t, 1, chunk("one")); !out.Persisted || out.AckID != "" {
		t.Fatalf("a chunk whose write was given up is answered %+v, want it taken and not acked", out)
	}
	givenUp := time.Now()
	if got := countLogLines(t, logs, failed); got != 1 {
		t.Fatalf("%d calls to the held store logged as failed, want the one given up", got)
	}
	// The store answers again, but the pause is not over: not asked.
	release()
	two := rig.send(ctx, t, 1, chunk("two"))
	paused := held()
	if (two.AckID != "") != (paused == 1) {
		t.Fatalf("a chunk sent during the pause is acked %q with %d held", two.AckID, paused)
	}
	if took := time.Since(start); paused != 0 && took < pause {
		t.Fatalf("%d chunks held %s after a call was given up, want the store left alone for %s", paused, took, pause)
	}
	time.Sleep(time.Until(givenUp.Add(pause)))
	if out := rig.send(ctx, t, 1, chunk("three")); out.AckID == "" {
		t.Fatal("a chunk stored once the pause is over is not acked")
	}
	if n := held(); n != paused+1 {
		t.Fatalf("%d chunks held once the pause is over, want %d: the last one stored", n, paused+1)
	}
	if got := countLogLines(t, logs, failed); got != 1 {
		t.Fatalf("%d calls logged as failed, want 1: one not made is not a warning", got)
	}
}

// TestRequestSegment_AckedOnceItsFateIsSettled proves what a chunk's ack
// says: the chunk is held, or never will be. One the store holds, a replay
// of it, one past the turn's bound and one of a turn whose repository was
// turned off since are acked; one whose write failed is
// not, its step reads incomplete, and once it is sent again the step reads
// stored, though its manifest came before.
func TestRequestSegment_AckedOnceItsFateIsSettled(t *testing.T) {
	ctx := context.Background()
	rig := newTransportRig(ctx, t, true, true)
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := rig.pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	body := []byte(`{"system":"rules","messages":[]}`)
	layout, segments, err := decisiontrace.Cut(body, []decisiontrace.RequestSpan{{Kind: "runtime_prompt", Start: 11, End: 16}})
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	chunks := standInSegments(rig.sessionID.String(), rig.promptID, segments)
	send := func(name string, c sandboxws.RequestSegment, acked bool) {
		t.Helper()
		want := ""
		if acked {
			want = *c.AckId
		}
		if out := rig.send(ctx, t, 1, c); out.AckID != want {
			t.Fatalf("%s: acked %q, want %q", name, out.AckID, want)
		}
	}
	reads := func(want requeststore.ReadState) {
		t.Helper()
		if read, err := rig.store.Read(ctx, rig.sessionID, "s1"); err != nil || read.State != want {
			t.Fatalf("the step reads %s (%s), %v; want %s", read.State, read.Reason, err, want)
		}
	}
	send("held", chunks[0], true)
	send("replayed", chunks[0], true)
	for _, c := range chunks[2:] {
		send("held", c, true)
	}
	exec(`CREATE FUNCTION refuse_chunk() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	exec(`CREATE TRIGGER refuse_chunk BEFORE INSERT ON turn_request_segments FOR EACH ROW EXECUTE FUNCTION refuse_chunk()`)
	send("its write failed", chunks[1], false)
	exec(`DROP TRIGGER refuse_chunk ON turn_request_segments`)
	rig.send(ctx, t, 1, standInManifest(t, rig.sessionID.String(), "s1", layout))
	reads(requeststore.ReadNotStored)
	send("sent again", chunks[1], true)
	reads(requeststore.ReadStored)

	exec(`UPDATE turns SET request_store_bytes = $2 WHERE id = $1`, rig.turnID, platform.MaxTurnRequestStoreBytes)
	past := standInSegments(rig.sessionID.String(), rig.promptID, []decisiontrace.RequestSegment{{SHA256: strings.Repeat("ab", 32), Data: []byte("past the bound")}})
	send("past the turn's bound", past[0], true)
	if n := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments`); n != len(chunks) {
		t.Fatalf("%d chunks held, want the request's %d", n, len(chunks))
	}

	exec(`UPDATE turns SET request_store_bytes = 0 WHERE id = $1`, rig.turnID)
	setRequestStore(ctx, t, rig.store, "acme/app", false)
	send("its repository turned off since", past[0], true)
	if n := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments`); n != 0 {
		t.Fatalf("%d chunks held once the store is off", n)
	}
}

// commitCutter closes the next connection that commits once armed, before
// the COMMIT leaves.
type commitCutter struct{ armed atomic.Bool }

type cutConn struct {
	net.Conn
	cutter *commitCutter
}

func (c cutConn) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("commit\x00")) && c.cutter.armed.CompareAndSwap(true, false) {
		_ = c.Close()
		return 0, errors.New("connection lost")
	}
	return c.Conn.Write(b)
}

// TestRequestSegment_NotAckedWhenItsEventIsLost proves that an event whose
// own transaction failed at its commit, so that its chunks were never handed
// to the store, is not acked: the agent sends them again, and they are held.
func TestRequestSegment_NotAckedWhenItsEventIsLost(t *testing.T) {
	ctx := context.Background()
	cutter := &commitCutter{}
	config := newTestPool(t).Config()
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		conn, err := d.DialContext(ctx, network, addr)
		return cutConn{conn, cutter}, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("NewWithConfig: %v", err)
	}
	t.Cleanup(pool.Close)
	rig := newTransportRigOn(ctx, t, pool, true, true)
	sum := sha256.Sum256([]byte("one"))
	chunk := standInSegments(rig.sessionID.String(), rig.promptID, []decisiontrace.RequestSegment{{SHA256: hex.EncodeToString(sum[:]), Data: []byte("one")}})[0]
	cutter.armed.Store(true)
	for i, want := range []string{"", *chunk.AckId} {
		out := rig.send(ctx, t, 1, chunk)
		held := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments`)
		if out.AckID != want || held != i || cutter.armed.Load() {
			t.Fatalf("send %d: acked %q with %d chunks held (commit cut: %v), want %q and %d", i+1, out.AckID, held, !cutter.armed.Load(), want, i)
		}
	}
}

// TestRequestStore_StepWriteGivenUp proves the bound on what a manifest
// writes to the store: while the store does not answer, the manifest is
// recorded, its write is given up after RequestStoreCallTimeout, and the
// actor goes on to the next event (send returns only then). The step has no
// stored request.
func TestRequestStore_StepWriteGivenUp(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*sandboxws.StepManifest)
	}{
		{"a layout", func(*sandboxws.StepManifest) {}},
		{"a request not segmented", func(m *sandboxws.StepManifest) { m.RequestParts, m.Segmented = nil, false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureDefaultLoggerJSONSync(t)
			ctx := context.Background()
			rig := newTransportRig(ctx, t, true, true, func(to *platform.Timeouts) { to.RequestStoreCallTimeout = 200 * time.Millisecond })
			layout, _, err := decisiontrace.Cut([]byte(`{"system":"rules"}`), []decisiontrace.RequestSpan{{Kind: "runtime_prompt", Start: 11, End: 16}})
			if err != nil {
				t.Fatalf("Cut: %v", err)
			}
			manifest := standInManifest(t, rig.sessionID.String(), "s1", layout)
			tc.edit(&manifest)
			release := holdRepoSettings(ctx, t, rig.pool)
			defer release()
			rig.send(ctx, t, 1, manifest)
			if got := countLogLines(t, logs, "sessionactor: recording a step's stored request failed"); got != 1 {
				t.Fatalf("%d writes to the held store logged as failed, want the one given up", got)
			}
			if n := rig.count(ctx, t, `SELECT count(*) FROM turn_step_manifests WHERE session_id = $1`, rig.sessionID); n != 1 {
				t.Fatalf("%d manifests recorded, want 1: it never depends on the store", n)
			}
			if n := rig.count(ctx, t, `SELECT count(*) FROM turn_step_requests`); n != 0 {
				t.Fatalf("%d steps' requests recorded by a write given up, want none", n)
			}
		})
	}
}

// TestRequestStore_StopsATurnWhoseRepositoriesCannotBeNamedAnyMore proves
// that a turn decided under repositories its session no longer has is
// stopped at its next dispatch, even when the new ones cannot be named:
// the store is asked under none, never left unasked.
func TestRequestStore_StopsATurnWhoseRepositoriesCannotBeNamedAnyMore(t *testing.T) {
	ctx := context.Background()
	rig := newTransportRig(ctx, t, true, true)
	session := mustSession(ctx, t, rig.pool, rig.sessionID)
	session.Repos = []byte(`[{"name":"app","url":"https://example.invalid/acme/app.git","branch":null}]`)
	if rig.actor.decideRequestStore(ctx, &dispatchPlan{turnID: rig.turnID, sessionRow: session}) {
		t.Fatal("a turn whose session's repository cannot be named stores")
	}
	if n := rig.count(ctx, t, `SELECT count(*) FROM turns WHERE id = $1 AND NOT request_store AND request_store_repos = '{acme/app}'`, rig.turnID); n != 1 {
		t.Fatal("the turn still stores, or lost the repositories it was decided under")
	}
}

// TestRequestStore_ReplayedManifestWritesAFailedLayout proves that a step's
// layout whose write failed after its manifest was committed is written when
// the manifest is replayed, even once the turn has ended; and that a replay
// of a step already stored leaves it as it is.
func TestRequestStore_ReplayedManifestWritesAFailedLayout(t *testing.T) {
	ctx := context.Background()
	rig := newTransportRig(ctx, t, true, true)
	body, spans := []byte(`{"system":"rules","messages":[]}`), []decisiontrace.RequestSpan{{Kind: "runtime_prompt", Start: 11, End: 16}}
	layout, segments, err := decisiontrace.Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	for _, c := range standInSegments(rig.sessionID.String(), rig.promptID, segments) {
		rig.send(ctx, t, 1, c)
	}
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := rig.pool.Exec(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	reads := func() (requeststore.ReadState, string) {
		t.Helper()
		read, err := rig.store.Read(ctx, rig.sessionID, "s1")
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		return read.State, read.Reason
	}
	exec(`CREATE FUNCTION refuse_step() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	exec(`CREATE TRIGGER refuse_step BEFORE INSERT ON turn_step_requests FOR EACH ROW EXECUTE FUNCTION refuse_step()`)
	manifest := standInManifest(t, rig.sessionID.String(), "s1", layout)
	rig.send(ctx, t, 1, manifest)
	if state, reason := reads(); state != requeststore.ReadNotStored || reason != requeststore.ReasonNotReceived {
		t.Fatalf("the step reads %s (%s) after its write failed; want not_stored (not_received)", state, reason)
	}
	exec(`DROP TRIGGER refuse_step ON turn_step_requests`)
	exec(`UPDATE turns SET status = 'completed', completed_at = now() WHERE id = $1`, rig.turnID)
	for range 2 {
		rig.send(ctx, t, 1, manifest)
		if state, reason := reads(); state != requeststore.ReadStored {
			t.Fatalf("the step reads %s (%s) once its manifest is replayed; want stored", state, reason)
		}
	}
	if n := rig.count(ctx, t, `SELECT count(*) FROM turn_step_manifests WHERE session_id = $1`, rig.sessionID); n != 1 {
		t.Fatalf("%d manifests recorded for one sent three times", n)
	}
}

// TestRequestStore_ManifestOutlivesItsLayout proves that a step's manifest
// is recorded whatever its request's layout is worth: one the schema
// refuses is left out, the step reading not_received; and an actor with no
// store records the manifest and reads no layout. A manifest that is wrong
// elsewhere is still refused whole.
func TestRequestStore_ManifestOutlivesItsLayout(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	part := func(ref string) []any {
		return []any{map[string]any{"sha256": sha, "bytes": 1, "kind": "tool_result", "ref": ref}}
	}
	for _, tc := range []struct {
		name  string
		wired bool
		parts any
		edit  func(map[string]any)
		want  int
	}{
		{"an empty layout", true, []any{}, nil, 1},
		{"a part with no field", true, []any{map[string]any{}}, nil, 1},
		{"a ref past its bound", true, part(strings.Repeat("r", 257)), nil, 1},
		{"a layout that is no list", true, "all of it", nil, 1},
		{"an actor with no store", false, part("call_1"), nil, 1},
		{"no stepId", true, part("call_1"), func(m map[string]any) { delete(m, "stepId") }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureDefaultLoggerJSONSync(t)
			ctx := context.Background()
			rig := newTransportRig(ctx, t, true, tc.wired)
			raw, _ := stepManifestRaw(t, rig.sessionID.String(), 1, "s1", nil)
			var evt map[string]any
			if err := json.Unmarshal(raw, &evt); err != nil {
				t.Fatalf("decode the manifest: %v", err)
			}
			evt["requestParts"] = tc.parts
			if tc.edit != nil {
				tc.edit(evt)
			}
			rig.send(ctx, t, 1, evt)
			if n := rig.count(ctx, t, `SELECT count(*) FROM turn_step_manifests WHERE session_id = $1`, rig.sessionID); n != tc.want {
				t.Fatalf("%d manifests recorded, want %d", n, tc.want)
			}
			if n := rig.count(ctx, t, `SELECT count(*) FROM turn_step_requests`); n != 0 {
				t.Fatalf("%d steps' requests recorded, want none", n)
			}
			if got := countLogLines(t, logs, "sessionactor: recording a step's stored request failed"); got != 0 {
				t.Fatalf("%d layouts handed to the store, want none", got)
			}
		})
	}
}

// TestRequestSegment_OutOfBoundsRefusedBeforeItIsDecoded proves that the
// actor refuses a chunk past its bounds itself, never the store: data whose
// base64 is longer than a chunk's is refused before it is decoded, and
// data one byte past a chunk's bound (which encodes to as many characters
// as a whole chunk) once it is decoded, before the store is asked.
func TestRequestSegment_OutOfBoundsRefusedBeforeItIsDecoded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bytes int
		msg   string
	}{
		{"longer base64 than a chunk's", platform.MaxRequestSegmentChunkBytes + 3, "sessionactor: request_segment announces more than its bounds; storing nothing"},
		{"one byte past a chunk", platform.MaxRequestSegmentChunkBytes + 1, "sessionactor: request_segment data past an event's bound; storing nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureDefaultLoggerJSONSync(t)
			ctx := context.Background()
			rig := newTransportRig(ctx, t, true, true)
			over := make([]byte, tc.bytes)
			sum := sha256.Sum256(over)
			rig.send(ctx, t, 1, sandboxws.RequestSegment{
				Type: "request_segment", MessageId: uuid.NewString(), SessionId: rig.sessionID.String(), Gen: 1,
				PromptMessageId: rig.promptID, Sha256: hex.EncodeToString(sum[:]), Chunk: 0, Chunks: 1,
				Data: base64.StdEncoding.EncodeToString(over),
			})
			if got := countLogLines(t, logs, tc.msg); got != 1 {
				t.Fatalf("%d refusals %q by the actor, want 1", got, tc.msg)
			}
			if got := countLogLines(t, logs, "sessionactor: storing a request segment's chunks failed"); got != 0 {
				t.Fatalf("the store was asked to write an out-of-bounds chunk %d times", got)
			}
			if n := rig.count(ctx, t, `SELECT count(*) FROM turn_request_segments`); n != 0 {
				t.Fatalf("%d chunks held", n)
			}
		})
	}
}
