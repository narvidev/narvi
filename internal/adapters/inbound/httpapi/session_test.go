package httpapi

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestSessionToDTO_SpawnSourcePassesThrough pins the platform's side of
// Session.spawnSource being an OPEN enum (contracts/manifest.json's
// openEnums): whatever sessions.spawn_source holds is scanned as it is and
// reaches the wire as it is -- including a value this binary has no
// constant for, which an older binary reads during a rolling deploy once a
// newer migration has added it. It is never dropped, rewritten to a known
// source, or turned into an error; tolerating it is the consumer's job.
func TestSessionToDTO_SpawnSourcePassesThrough(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stored string
	}{
		{name: "a known source", stored: "slack"},
		{name: "a source this binary predates", stored: "a_future_source"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source sqlcgen.SessionSpawnSource
			if err := source.Scan([]byte(tc.stored)); err != nil {
				t.Fatalf("Scan(%q) = %v, want nil", tc.stored, err)
			}

			body, err := json.Marshal(sessionToDTO(sqlcgen.Session{SpawnSource: source, Repos: []byte("[]")}))
			if err != nil {
				t.Fatalf("marshal session DTO: %v", err)
			}
			var wire struct {
				SpawnSource *string `json:"spawnSource"`
			}
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Fatalf("unmarshal %s: %v", body, err)
			}
			if wire.SpawnSource == nil || *wire.SpawnSource != tc.stored {
				t.Errorf("spawnSource on the wire = %v, want %q (body %s)", wire.SpawnSource, tc.stored, body)
			}
		})
	}
}

// TestSessionToDTO_McpSource pins the REST side of the 'mcp' source
// (technical plan §43.1): a session recorded with it reaches the wire as
// "mcp", never coerced to another source or dropped, and the generated
// contract names it, so a Go consumer decoding into restdtos.Session
// accepts it rather than refusing an unknown enum value.
func TestSessionToDTO_McpSource(t *testing.T) {
	t.Parallel()
	body, err := json.Marshal(sessionToDTO(sqlcgen.Session{SpawnSource: sqlcgen.SessionSpawnSourceMcp, Repos: []byte("[]")}))
	if err != nil {
		t.Fatalf("marshal session DTO: %v", err)
	}
	var wire struct {
		SpawnSource *string `json:"spawnSource"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("unmarshal %s: %v", body, err)
	}
	if wire.SpawnSource == nil || *wire.SpawnSource != "mcp" {
		t.Errorf("spawnSource on the wire = %v, want \"mcp\" (body %s)", wire.SpawnSource, body)
	}

	var source restdtos.SessionSpawnSource
	if err := json.Unmarshal([]byte(`"mcp"`), &source); err != nil {
		t.Fatalf("restdtos.SessionSpawnSource refuses \"mcp\": %v", err)
	}
	if source != restdtos.SessionSpawnSourceMcp {
		t.Errorf("decoded %q, want %q", source, restdtos.SessionSpawnSourceMcp)
	}
}

// TestSessionDTO_Runtime pins Session.runtime (technical plan §45.3,
// contracts 1.39.0): the runtime a session's row records reaches the wire
// as it is stored, on the single-session shape (GET and POST
// /api/sessions, MCP narvi_get_session and narvi_create_session) and on
// the list's, and the body decodes through the contract's generated
// type, which requires the key and its pattern.
func TestSessionDTO_Runtime(t *testing.T) {
	t.Parallel()
	running := sqlcgen.SandboxStatusReady
	for _, tc := range []struct {
		name   string
		stored string
		list   bool
	}{
		{name: "opencode", stored: "opencode"},
		{name: "pi", stored: "pi"},
		{name: "pi, in the list", stored: "pi", list: true},
		{name: "a runtime this binary does not know", stored: "next-runtime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := sqlcgen.Session{
				ID:           pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
				Status:       sqlcgen.SessionStatusActive,
				SpawnSource:  sqlcgen.SessionSpawnSourceWeb,
				Repos:        []byte("[]"),
				AgentRuntime: tc.stored,
			}
			dto := sessionToDTO(row)
			if tc.list {
				dto = sessionRowToDTO(row, &running)
			}
			body, err := json.Marshal(dto)
			if err != nil {
				t.Fatalf("marshal session DTO: %v", err)
			}
			var wire map[string]any
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Fatalf("unmarshal %s: %v", body, err)
			}
			if got, ok := wire["runtime"].(string); !ok || got != tc.stored {
				t.Errorf("runtime on the wire = %#v, want %q (body %s)", wire["runtime"], tc.stored, body)
			}
			var decoded restdtos.Session
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("the body does not decode through restdtos.Session: %v\n%s", err, body)
			}
			if decoded.Runtime != tc.stored {
				t.Errorf("decoded runtime = %q, want %q", decoded.Runtime, tc.stored)
			}
		})
	}
}

// TestSessionDTO_CreatorKey pins where Session.creator reaches the wire
// (technical plan §13.3, §6.3): the single read (sessionReadToDTO) always
// carries the key, the creator's user id and display name and nothing
// else, or null when no person is named; the create, its replay
// (sessionToDTO) and the list (sessionRowToDTO) never carry it.
func TestSessionDTO_CreatorKey(t *testing.T) {
	t.Parallel()
	creatorID := pgtype.UUID{Bytes: [16]byte{7}, Valid: true}
	name := "Ada Lovelace"
	ready := sqlcgen.SandboxStatusReady
	row := func(createdBy pgtype.UUID) sqlcgen.Session {
		return sqlcgen.Session{
			ID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}, Status: sqlcgen.SessionStatusActive,
			SpawnSource: sqlcgen.SessionSpawnSourceWeb, CreatedBy: createdBy, Repos: []byte("[]"), AgentRuntime: "opencode",
		}
	}
	for _, tc := range []struct {
		name string
		dto  any
		// present: the key is on the wire; want: its value when present
		// (nil for null).
		present bool
		want    map[string]any
	}{
		{
			name:    "the read, a person's session",
			dto:     sessionReadToDTO(sqlcgen.GetSessionWithCreatorRow{Session: row(creatorID), CreatorDisplayName: &name}),
			present: true,
			want:    map[string]any{"userId": creatorID.String(), "displayName": name},
		},
		{
			name:    "the read, a session no person started",
			dto:     sessionReadToDTO(sqlcgen.GetSessionWithCreatorRow{Session: row(pgtype.UUID{})}),
			present: true,
		},
		{
			name:    "the read, a creator id the join named no one for",
			dto:     sessionReadToDTO(sqlcgen.GetSessionWithCreatorRow{Session: row(creatorID)}),
			present: true,
		},
		{name: "the create and its replay", dto: sessionToDTO(row(creatorID))},
		{name: "the list", dto: sessionRowToDTO(row(creatorID), &ready)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := json.Marshal(tc.dto)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(body, &wire); err != nil {
				t.Fatalf("unmarshal %s: %v", body, err)
			}
			raw, present := wire["creator"]
			if present != tc.present {
				t.Fatalf("creator key present = %v, want %v (body %s)", present, tc.present, body)
			}
			if !present {
				return
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal creator %s: %v", raw, err)
			}
			if tc.want == nil {
				if got != nil || string(raw) != "null" {
					t.Fatalf("creator = %s, want null", raw)
				}
				return
			}
			if len(got) != len(tc.want) || got["userId"] != tc.want["userId"] || got["displayName"] != tc.want["displayName"] {
				t.Fatalf("creator = %s, want exactly %v", raw, tc.want)
			}
			var decoded restdtos.Session
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatalf("the body does not decode through restdtos.Session: %v\n%s", err, body)
			}
			if decoded.Creator == nil || decoded.Creator.UserId != creatorID.String() || decoded.Creator.DisplayName != name {
				t.Fatalf("decoded creator = %+v, want %s %q", decoded.Creator, creatorID.String(), name)
			}
		})
	}
}
