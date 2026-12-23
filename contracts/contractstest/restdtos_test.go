package contractstest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
)

// rest/v1/dtos.schema.json deliberately has no top-level oneOf (§6.3:
// "independent named payloads, not a discriminated union"), so each DTO is
// validated against its own $defs entry.
const restDTOsSchemaPath = "rest/v1/dtos.schema.json"

func TestSessionRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/Session")

	createdAt := time.Date(2026, 7, 15, 9, 0, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 7, 16, 10, 30, 0, 0, time.UTC)

	t.Run("ActiveSession", func(t *testing.T) {
		title := "Fix the failing test"
		createdBy := testSessionID
		roundTrip(t, sch, restdtos.Session{
			Id:            testSessionID,
			Title:         &title,
			Status:        restdtos.SessionStatusActive,
			FailureReason: nil,
			Archived:      false,
			SpawnSource:   restdtos.SessionSpawnSourceWeb,
			CreatedBy:     &createdBy,
			CreatedAt:     createdAt,
			UpdatedAt:     updatedAt,
			Repos: []restdtos.AutomationReposElem{
				{Name: "acme/narvi", Url: "https://example.invalid/acme/narvi.git", Branch: nil},
			},
			// SandboxStatus stays nil: this is what GetSession returns
			// for every session (see Session.sandboxStatus's own schema
			// doc comment -- only ListSessions ever populates it).
			SandboxStatus: nil,
			Runtime:       "opencode",
		})
	})

	t.Run("FailedSessionWithReason", func(t *testing.T) {
		// status/failureReason/spawnSource enums MUST match
		// migrations/000004_sessions.up.sql exactly (session_status,
		// session_failure_reason, session_spawn_source).
		roundTrip(t, sch, restdtos.Session{
			Id:            testSessionID,
			Title:         nil,
			Status:        restdtos.SessionStatusFailed,
			FailureReason: &restdtos.SessionFailureReason{Value: "timeout"},
			Archived:      true,
			SpawnSource:   restdtos.SessionSpawnSourceGithub,
			CreatedBy:     nil,
			CreatedAt:     createdAt,
			UpdatedAt:     updatedAt,
			Repos:         []restdtos.AutomationReposElem{},
			SandboxStatus: &restdtos.SessionSandboxStatus{Value: "failed"},
			Runtime:       "pi",
		})
	})

	// runtime (technical plan §45.3) is required and holds
	// TurnFacts.runtimeName's pattern, not an enum: a runtime this
	// release does not ship still validates, a name outside the pattern
	// or a missing one does not, in the schema and in the generated
	// decoder alike.
	t.Run("Runtime", func(t *testing.T) {
		valid, err := json.Marshal(restdtos.Session{
			Id: testSessionID, Status: restdtos.SessionStatusActive, SpawnSource: restdtos.SessionSpawnSourceWeb,
			CreatedAt: createdAt, UpdatedAt: updatedAt, Repos: []restdtos.AutomationReposElem{}, Runtime: "pi",
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name    string
			runtime any
			absent  bool
			wantErr bool
		}{
			{name: "pi", runtime: "pi"},
			{name: "a runtime this release does not ship", runtime: "next-runtime-2"},
			{name: "absent", absent: true, wantErr: true},
			{name: "null", runtime: nil, wantErr: true},
			{name: "empty", runtime: "", wantErr: true},
			{name: "upper case", runtime: "Pi", wantErr: true},
			{name: "a trailing hyphen", runtime: "pi-", wantErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var doc map[string]any
				if err := json.Unmarshal(valid, &doc); err != nil {
					t.Fatal(err)
				}
				if tc.absent {
					delete(doc, "runtime")
				} else {
					doc["runtime"] = tc.runtime
				}
				data, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				schemaErr := validateJSON(t, sch, data)
				var decoded restdtos.Session
				decodeErr := json.Unmarshal(data, &decoded)
				if (schemaErr != nil) != tc.wantErr || (decodeErr != nil) != tc.wantErr {
					t.Fatalf("schema: %v, decoder: %v; want an error from both: %v\n%s", schemaErr, decodeErr, tc.wantErr, data)
				}
			})
		}
	})

	// creator (technical plan §13.3, §6.3) is optional: absent from every
	// response but the single read, null there when no person is named,
	// otherwise a user id and a display name and nothing else -- an email
	// or a role beside them is refused, as is a creator missing either.
	t.Run("Creator", func(t *testing.T) {
		createdBy := testSessionID
		named := restdtos.Session{
			Id: testSessionID, Status: restdtos.SessionStatusActive, SpawnSource: restdtos.SessionSpawnSourceWeb,
			CreatedBy: &createdBy, CreatedAt: createdAt, UpdatedAt: updatedAt, Repos: []restdtos.AutomationReposElem{}, Runtime: "opencode",
			Creator: &restdtos.SessionCreator{UserId: testSessionID, DisplayName: "Ada Lovelace"},
		}
		roundTrip(t, sch, named)

		valid, err := json.Marshal(named)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name    string
			creator any
			absent  bool
			wantErr bool
		}{
			{name: "named", creator: map[string]any{"userId": testSessionID, "displayName": "Ada Lovelace"}},
			{name: "null", creator: nil},
			{name: "absent", absent: true},
			{name: "an email beside the name", creator: map[string]any{"userId": testSessionID, "displayName": "Ada Lovelace", "email": "ada@example.com"}, wantErr: true},
			{name: "a role beside the name", creator: map[string]any{"userId": testSessionID, "displayName": "Ada Lovelace", "role": "admin"}, wantErr: true},
			{name: "no display name", creator: map[string]any{"userId": testSessionID}, wantErr: true},
			{name: "no user id", creator: map[string]any{"displayName": "Ada Lovelace"}, wantErr: true},
			{name: "a user id that is not a uuid", creator: map[string]any{"userId": "ada", "displayName": "Ada Lovelace"}, wantErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var doc map[string]any
				if err := json.Unmarshal(valid, &doc); err != nil {
					t.Fatal(err)
				}
				if tc.absent {
					delete(doc, "creator")
				} else {
					doc["creator"] = tc.creator
				}
				data, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				if err := validateJSON(t, sch, data); (err != nil) != tc.wantErr {
					t.Fatalf("schema: %v, want an error: %v\n%s", err, tc.wantErr, data)
				}
			})
		}
	})
}

func TestCreateSessionRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateSessionRequest")

	title := "New session"
	prompt := "implement the feature"
	modelID := "claude-sonnet-5"
	branch := "main"
	// buildModelID is deliberately distinct from modelID above (audit finding
	// L16: BuildModelId had zero round-trip coverage anywhere in this file,
	// despite its own unusual type alias/struct tag, contracts/gen/go/
	// restdtos/restdtos.go's own CreateSessionRequestBuildModelId) -- a
	// reader diffing this fixture's own two model-id values against the
	// assertions below can tell modelID (the PLAN turn's own model) apart
	// from buildModelID (the eventual approval-dispatched IMPLEMENTATION
	// turn's own model, §12.2 item 3's own "plan: opus · build: sonnet").
	buildModelID := "claude-opus-4-8"

	roundTrip(t, sch, restdtos.CreateSessionRequest{
		SpawnSource: restdtos.CreateSessionRequestSpawnSourceSlack,
		Title:       &title,
		Prompt:      &prompt,
		Repos: []restdtos.CreateSessionRequestReposElem{
			{Name: "narvi", Url: "https://github.com/narvidev/narvi.git", Branch: &branch},
		},
		ModelId:      &modelID,
		PlanMode:     true,
		BuildModelId: restdtos.CreateSessionRequestBuildModelId(&buildModelID),
	})
}

func TestCreateSessionRequestRoundTrip_NullOptionals(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateSessionRequest")

	// title/prompt/modelId null, and no first turn dispatched (§5.1 "single
	// CreateSessionRequest" shape used by every ingress surface).
	// BuildModelId is deliberately left at its Go zero value (nil) too --
	// unlike title/prompt/modelId above, this key is genuinely OPTIONAL
	// (`omitempty` in its own struct tag, see restdtos.
	// CreateSessionRequestBuildModelId's own schema doc comment), so a nil
	// value here exercises "the key is absent from the request body
	// entirely" rather than "present with a null value" -- the null-value
	// case is exercised by TestCreateSessionRequestRoundTrip's own explicit
	// buildModelID above.
	roundTrip(t, sch, restdtos.CreateSessionRequest{
		SpawnSource: restdtos.CreateSessionRequestSpawnSourceLinear,
		Title:       nil,
		Prompt:      nil,
		Repos: []restdtos.CreateSessionRequestReposElem{
			{Name: "narvi", Url: "https://github.com/narvidev/narvi.git", Branch: nil},
		},
		ModelId:  nil,
		PlanMode: false,
	})
}

func TestCreateTurnRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateTurnRequest")

	modelID := "claude-sonnet-5"
	// AttachmentIds populated (§28.5; review-fix coverage
	// addition, FIX H) -- this field had zero round-trip coverage before
	// this batch anywhere in this file.
	roundTrip(t, sch, restdtos.CreateTurnRequest{
		Prompt:        "continue where we left off",
		ModelId:       &modelID,
		PlanMode:      true,
		AttachmentIds: []string{testUploadID},
	})
}

func TestCreateTurnRequestRoundTrip_NullModelId(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateTurnRequest")

	roundTrip(t, sch, restdtos.CreateTurnRequest{
		Prompt:   "do the thing",
		ModelId:  nil,
		PlanMode: false,
	})
}

// TestCreateSessionRequestRoundTrip_WithEffort (§29.8) exercises
// effort/buildEffort with real, non-null values -- mirrors
// TestCreateSessionRequestRoundTrip's own modelId/buildModelId fixture
// immediately above (deliberately distinct values, same reasoning: a
// reader diffing effort against buildEffort can tell the PLAN turn's own
// value apart from the eventual IMPLEMENTATION turn's).
func TestCreateSessionRequestRoundTrip_WithEffort(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateSessionRequest")

	prompt := "implement the feature"
	modelID := "openai/gpt-5.3-codex-spark"
	effort := "high"
	buildEffort := "medium"

	roundTrip(t, sch, restdtos.CreateSessionRequest{
		SpawnSource: restdtos.CreateSessionRequestSpawnSourceWeb,
		Prompt:      &prompt,
		Repos: []restdtos.CreateSessionRequestReposElem{
			{Name: "narvi", Url: "https://github.com/narvidev/narvi.git"},
		},
		ModelId:     &modelID,
		Effort:      restdtos.CreateSessionRequestEffort(&effort),
		PlanMode:    true,
		BuildEffort: restdtos.CreateSessionRequestBuildEffort(&buildEffort),
	})
}

// TestCreateTurnRequestRoundTrip_WithEffort (§29.8) mirrors
// TestCreateTurnRequestRoundTrip's own modelId fixture, one field over.
func TestCreateTurnRequestRoundTrip_WithEffort(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateTurnRequest")

	modelID := "anthropic/claude-sonnet-4-5"
	effort := "max"

	roundTrip(t, sch, restdtos.CreateTurnRequest{
		Prompt:   "continue where we left off",
		ModelId:  &modelID,
		Effort:   restdtos.CreateTurnRequestEffort(&effort),
		PlanMode: false,
	})
}

// TestCreateSessionRequestRoundTrip_WithEpistemicCheckEnabled (
// §20.4) exercises epistemicCheckEnabled with a real, non-null value --
// mirrors TestCreateSessionRequestRoundTrip_WithEffort's own
// buildEffort fixture immediately above. The absent-key case (this
// field's own Go zero value, nil -- "the key is absent from the request
// body entirely", exactly like BuildModelId's own precedent) is already
// exercised by TestCreateSessionRequestRoundTrip_NullOptionals above,
// which never sets it either.
func TestCreateSessionRequestRoundTrip_WithEpistemicCheckEnabled(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateSessionRequest")

	prompt := "implement the feature"
	enabled := true

	roundTrip(t, sch, restdtos.CreateSessionRequest{
		SpawnSource: restdtos.CreateSessionRequestSpawnSourceWeb,
		Prompt:      &prompt,
		Repos: []restdtos.CreateSessionRequestReposElem{
			{Name: "narvi", Url: "https://github.com/narvidev/narvi.git"},
		},
		PlanMode:              false,
		EpistemicCheckEnabled: restdtos.CreateSessionRequestEpistemicCheckEnabled(&enabled),
	})
}

// TestPostEpistemicOutcomeRequestRoundTrip ("builder epistemic
// pre-action check", §20.2) covers all three EpistemicOutcome values --
// mirrors internal/domain/turn.AllEpistemicOutcomes' own exhaustive-list
// discipline, one layer up at the wire-contract level, so a fourth value
// added to one side without the other fails a test instead of silently
// drifting.
func TestPostEpistemicOutcomeRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PostEpistemicOutcomeRequest")

	for _, outcome := range []restdtos.PostEpistemicOutcomeRequestOutcome{
		restdtos.PostEpistemicOutcomeRequestOutcomeNone,
		restdtos.PostEpistemicOutcomeRequestOutcomeMinor,
		restdtos.PostEpistemicOutcomeRequestOutcomeStrong,
	} {
		t.Run(string(outcome), func(t *testing.T) {
			roundTrip(t, sch, restdtos.PostEpistemicOutcomeRequest{
				Outcome: outcome,
			})
		})
	}
}

func TestPostEpistemicOutcomeResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PostEpistemicOutcomeResponse")

	roundTrip(t, sch, restdtos.PostEpistemicOutcomeResponse{
		TurnId: testSessionID,
	})
}

// TestChatGPTLinkStatusRoundTrip_Pending exercises the ChatGPTLinkStatus
// (§29.3/§29.9) shape for an in-progress device-flow attempt --
// every optional field populated.
func TestChatGPTLinkStatusRoundTrip_Pending(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ChatGPTLinkStatus")

	verificationURL := "https://auth.openai.com/codex/device"
	userCode := "WDJB-MJHT"
	expiresAt := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)

	roundTrip(t, sch, restdtos.ChatGPTLinkStatus{
		Status:          restdtos.ChatGPTLinkStatusStatusPending,
		VerificationUrl: restdtos.ChatGPTLinkStatusVerificationUrl(&verificationURL),
		UserCode:        restdtos.ChatGPTLinkStatusUserCode(&userCode),
		ExpiresAt:       &expiresAt,
	})
}

// TestChatGPTLinkStatusRoundTrip_Unlinked exercises the "genuinely absent"
// case for every optional field (§29.3: unlinked/linked/needs_relink never
// populate verificationUrl/userCode/expiresAt at all).
func TestChatGPTLinkStatusRoundTrip_Unlinked(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ChatGPTLinkStatus")

	roundTrip(t, sch, restdtos.ChatGPTLinkStatus{
		Status: restdtos.ChatGPTLinkStatusStatusUnlinked,
	})
}

// TestChatGPTLinkStatusRoundTrip_NeedsRelink pins the Settings-card
// "reconnect your ChatGPT account" status value (§29.5's own terminal
// refresh-failure marker) round-trips too.
func TestChatGPTLinkStatusRoundTrip_NeedsRelink(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ChatGPTLinkStatus")

	roundTrip(t, sch, restdtos.ChatGPTLinkStatus{
		Status: restdtos.ChatGPTLinkStatusStatusNeedsRelink,
	})
}

// TestModelCatalogRoundTrip (§8.8's own "Catalog" deliverable) uses
// real, live-verified-against-the-pinned-OpenCode-1.17.15-binary values
// (this Step's own research pass) for both an OpenAI reasoning model
// (variants none/low/medium/high/xhigh, zero cost -- §29.10 risk 5:
// "subscription turns report cost 0") and an Anthropic one (variants
// high/max only -- proving variants really is per-model, never a fixed
// Narvi-side list, §29.8).
func TestModelCatalogRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ModelCatalog")

	roundTrip(t, sch, restdtos.ModelCatalog{
		Providers: []restdtos.ModelCatalogProvider{
			{
				Id: "openai",
				Models: []restdtos.ModelCatalogModel{
					{
						Id:            "gpt-5.3-codex-spark",
						Name:          "GPT-5.3 Codex Spark",
						ContextWindow: 128000,
						ToolCall:      true,
						Reasoning:     true,
						Variants:      []string{"none", "low", "medium", "high", "xhigh"},
						Cost:          restdtos.ModelCatalogCost{Input: 0, Output: 0},
					},
				},
			},
			{
				Id: "anthropic",
				Models: []restdtos.ModelCatalogModel{
					{
						Id:            "claude-sonnet-4-5",
						Name:          "Claude Sonnet 4.5",
						ContextWindow: 200000,
						ToolCall:      true,
						Reasoning:     true,
						Variants:      []string{"high", "max"},
						Cost: restdtos.ModelCatalogCost{
							Input: 3, Output: 15,
							CacheRead:  restdtos.ModelCatalogCostCacheRead(floatPtr(0.3)),
							CacheWrite: restdtos.ModelCatalogCostCacheWrite(floatPtr(3.75)),
						},
					},
				},
			},
		},
		// A model added in Settings and active at this pin (contracts
		// 1.47.0): pi only, the efforts its probe kept, the row's prices.
		SettingsModels: []restdtos.ModelCatalogSettingsModel{{
			Runtime: "pi", Provider: "anthropic", Id: "claude-next-1", Name: "Claude Next", ContextWindow: 200000,
			Variants: []string{"low", "medium"}, DefaultEffort: "medium",
			Cost: restdtos.AddedModelPrices{Input: 2.5, Output: 10, CacheRead: 0.25, CacheWrite: 0},
		}},
	})
}

// TestModelCatalog_SettingsModelsRequired: settingsModels is required and
// an array, possibly empty, of entries that each declare at least one
// effort (contracts 1.47.0).
func TestModelCatalog_SettingsModelsRequired(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ModelCatalog")
	roundTrip(t, sch, restdtos.ModelCatalog{Providers: []restdtos.ModelCatalogProvider{}, SettingsModels: []restdtos.ModelCatalogSettingsModel{}})
	entry := `{"runtime":"pi","provider":"anthropic","id":"claude-next-1","name":"Claude Next","contextWindow":200000,"variants":%s,"defaultEffort":"medium","cost":{"input":2.5,"output":10,"cacheRead":0,"cacheWrite":0}}`
	for _, tc := range []struct {
		name, body string
	}{
		{"settingsModels absent", `{"providers":[]}`},
		{"settingsModels null", `{"providers":[],"settingsModels":null}`},
		{"no effort", `{"providers":[],"settingsModels":[` + fmt.Sprintf(entry, `[]`) + `]}`},
		{"an unknown key", `{"providers":[],"settingsModels":[` + strings.TrimSuffix(fmt.Sprintf(entry, `["medium"]`), "}") + `,"baseUrl":"https://example.com"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateJSON(t, sch, []byte(tc.body)); err == nil {
				t.Fatalf("%s validates, want it refused", tc.body)
			}
		})
	}
}

// TestShadowComparisonReportRoundTrip (§8.8's own "shadow-comparison
// tooling for review" deliverable) exercises one completed turn and one
// still-processing turn (completedAt/durationSeconds null) side by side --
// the two most common real shapes a comparison would actually see.
func TestShadowComparisonReportRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ShadowComparisonReport")

	modelA := "anthropic/claude-sonnet-4-5"
	effortA := "high"
	modelB := "openai/gpt-5.3-codex-spark"
	effortB := "xhigh"
	createdA := time.Date(2026, 8, 7, 10, 0, 0, 0, time.UTC)
	dispatchedA := createdA.Add(time.Second)
	completedA := dispatchedA.Add(42 * time.Second)
	durationA := completedA.Sub(dispatchedA).Seconds()
	createdB := createdA.Add(time.Minute)
	dispatchedB := createdB.Add(time.Second)

	roundTrip(t, sch, restdtos.ShadowComparisonReport{
		TurnA: restdtos.ShadowComparisonTurn{
			TurnId:          testUploadID,
			SessionId:       testSessionID,
			ModelId:         restdtos.ShadowComparisonTurnModelId(&modelA),
			Effort:          restdtos.ShadowComparisonTurnEffort(&effortA),
			Status:          restdtos.ShadowComparisonTurnStatusCompleted,
			CreatedAt:       createdA,
			DispatchedAt:    &dispatchedA,
			CompletedAt:     &completedA,
			DurationSeconds: restdtos.ShadowComparisonTurnDurationSeconds(&durationA),
		},
		TurnB: restdtos.ShadowComparisonTurn{
			TurnId:       testUploadID,
			SessionId:    testSessionID,
			ModelId:      restdtos.ShadowComparisonTurnModelId(&modelB),
			Effort:       restdtos.ShadowComparisonTurnEffort(&effortB),
			Status:       restdtos.ShadowComparisonTurnStatusProcessing,
			CreatedAt:    createdB,
			DispatchedAt: &dispatchedB,
			// CompletedAt/DurationSeconds left nil: still processing.
		},
	})
}

func floatPtr(f float64) *float64 { return &f }

func TestCreateTurnResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateTurnResponse")

	roundTrip(t, sch, restdtos.CreateTurnResponse{
		Id:     testSessionID,
		Status: restdtos.CreateTurnResponseStatusPending,
	})
}

func TestWSTokenResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/WSTokenResponse")

	roundTrip(t, sch, restdtos.WSTokenResponse{
		Token:     "ws-token-abc",
		ExpiresAt: time.Date(2026, 7, 17, 9, 0, 0, 0, time.UTC),
	})
}

// --- Members/audit-log DTOs (audit finding: wire-contract,
// internal/adapters/inbound/httpapi/members.go) -- these 8 shapes used to
// be hand-written Go structs entirely outside this schema-driven codegen
// pipeline (§13.2/§13.3's own members API); promoted here as a pure
// migration, so the round-trip coverage below mirrors the Session/
// CreateSessionRequest precedent above exactly rather than inventing a new
// style.

func TestIdentityRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/Identity")

	roundTrip(t, sch, restdtos.Identity{
		Id:         testSessionID,
		Provider:   restdtos.IdentityProviderSlack,
		ExternalId: "U12345",
		LinkedVia:  restdtos.IdentityLinkedViaAdmin,
		CreatedAt:  time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC),
	})
}

func TestMemberRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/Member")

	createdAt := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)

	t.Run("WithIdentities", func(t *testing.T) {
		roundTrip(t, sch, restdtos.Member{
			Id:          testSessionID,
			Email:       "dev@example.com",
			DisplayName: "Dev Example",
			Role:        restdtos.MemberRoleMaintainer,
			Disabled:    false,
			CreatedAt:   createdAt,
			Identities: []restdtos.Identity{
				{
					Id:         testSandboxID,
					Provider:   restdtos.IdentityProviderGithub,
					ExternalId: "gh-12345",
					LinkedVia:  restdtos.IdentityLinkedViaAutoEmail,
					CreatedAt:  createdAt,
				},
			},
		})
	})

	t.Run("NoIdentities", func(t *testing.T) {
		// A member with zero currently-linked identities (e.g. a brand-new
		// account nobody has linked anything to yet) -- an empty, non-nil
		// slice here since this DTO's own "identities" key is schema-required
		// as a non-nullable array, and roundTrip's own reflect.DeepEqual
		// comparison needs marshal->unmarshal to reproduce whatever value
		// goes in.
		roundTrip(t, sch, restdtos.Member{
			Id:          testSandboxID,
			Email:       "disabled@example.com",
			DisplayName: "Disabled Example",
			Role:        restdtos.MemberRoleViewer,
			Disabled:    true,
			CreatedAt:   createdAt,
			Identities:  []restdtos.Identity{},
		})
	})
}

func TestPendingLinkPromptRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PendingLinkPrompt")

	roundTrip(t, sch, restdtos.PendingLinkPrompt{
		Provider:   restdtos.PendingLinkPromptProviderLinear,
		ExternalId: "user-abc",
		ExpiresAt:  time.Date(2026, 7, 25, 9, 0, 0, 0, time.UTC),
		CreatedAt:  time.Date(2026, 7, 24, 9, 0, 0, 0, time.UTC),
	})
}

func TestListMembersResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ListMembersResponse")

	createdAt := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	roundTrip(t, sch, restdtos.ListMembersResponse{
		Members: []restdtos.Member{
			{
				Id:          testSessionID,
				Email:       "dev@example.com",
				DisplayName: "Dev Example",
				Role:        restdtos.MemberRoleAdmin,
				Disabled:    false,
				CreatedAt:   createdAt,
				Identities:  []restdtos.Identity{},
			},
		},
		PendingLinkPrompts: []restdtos.PendingLinkPrompt{
			{
				Provider:   restdtos.PendingLinkPromptProviderSlack,
				ExternalId: "pending-slack-id",
				ExpiresAt:  createdAt.Add(time.Hour),
				CreatedAt:  createdAt,
			},
		},
	})
}

func TestAuditLogEntryRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/AuditLogEntry")

	createdAt := time.Date(2026, 7, 19, 8, 30, 0, 0, time.UTC)

	t.Run("WithActorAndCorrelation", func(t *testing.T) {
		actorUserID := testSessionID
		correlationID := "corr-abc-123"
		// Detail is json.RawMessage (goJSONSchema -> encoding/json.RawMessage
		// on this schema's own "detail" node, audit finding: LOW,
		// decode-then-re-encode precision loss) -- a compact literal with no
		// HTML-unsafe characters, so roundTrip's own marshal -> unmarshal ->
		// reflect.DeepEqual comparison isn't tripped up by encoding/json's
		// default HTML-escaping or by compact() reformatting whitespace that
		// wasn't there to begin with.
		roundTrip(t, sch, restdtos.AuditLogEntry{
			Id:            testSandboxID,
			ActorUserId:   &actorUserID,
			Action:        "member.role_changed",
			ResourceType:  "user",
			ResourceId:    testSessionID,
			Detail:        json.RawMessage(`{"from_role":"member","to_role":"maintainer"}`),
			CorrelationId: &correlationID,
			CreatedAt:     createdAt,
		})
	})

	t.Run("NoActorNoCorrelation", func(t *testing.T) {
		// Null actorUserId (a system/automation-attributed entry) and null
		// correlationId -- both nullable-but-required keys (§6.3's own
		// nullability convention: the key is always present, the value may
		// be null).
		roundTrip(t, sch, restdtos.AuditLogEntry{
			Id:            testSandboxID,
			ActorUserId:   nil,
			Action:        "identity.unlinked",
			ResourceType:  "identity",
			ResourceId:    testSessionID,
			Detail:        json.RawMessage(`{}`),
			CorrelationId: nil,
			CreatedAt:     createdAt,
		})
	})
}

func TestListAuditLogResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ListAuditLogResponse")

	roundTrip(t, sch, restdtos.ListAuditLogResponse{
		Entries: []restdtos.AuditLogEntry{
			{
				Id:            testSandboxID,
				ActorUserId:   nil,
				Action:        "identity.force_linked",
				ResourceType:  "identity",
				ResourceId:    testSessionID,
				Detail:        json.RawMessage(`{"provider":"github"}`),
				CorrelationId: nil,
				CreatedAt:     time.Date(2026, 7, 19, 8, 30, 0, 0, time.UTC),
			},
		},
	})
}

func TestUpdateMemberRoleRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/UpdateMemberRoleRequest")

	roundTrip(t, sch, restdtos.UpdateMemberRoleRequest{
		Role: "maintainer",
	})
}

func TestLinkMemberIdentityRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/LinkMemberIdentityRequest")

	roundTrip(t, sch, restdtos.LinkMemberIdentityRequest{
		Provider:   "slack",
		ExternalId: "U12345",
	})
}

// --- Plan DTOs (audit-fix batch: M3, completeness -- GET .../plans had no
// way to ever discover a planId; L14/L16, wire-contract -- planapprove.go's
// own hand-written planActionResponse struct) -- Plan/ListPlansResponse back
// the new GET /api/sessions/:id/plans; PlanActionResponse promotes
// planapprove.go's former hand-written response struct now that this same
// area has a real DTO-consuming sibling endpoint. Follows TestMemberRoundTrip/
// TestListMembersResponseRoundTrip's own exact pattern above.

func TestPlanRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/Plan")

	createdAt := time.Date(2026, 7, 26, 9, 0, 0, 0, time.UTC)

	t.Run("AwaitingApproval", func(t *testing.T) {
		// Never decided yet: decidedAt/decidedBy both null, planModelId set
		// (copied from the producing turn's own model_id at creation time).
		planModelID := "claude-opus-4-8"
		roundTrip(t, sch, restdtos.Plan{
			Id:          testSessionID,
			SessionId:   testSandboxID,
			Version:     1,
			Status:      restdtos.PlanStatusAwaitingApproval,
			PlanModelId: restdtos.PlanPlanModelId(&planModelID),
			CreatedAt:   createdAt,
			DecidedAt:   nil,
			DecidedBy:   nil,
		})
	})

	t.Run("DecidedApproved", func(t *testing.T) {
		// Decided: decidedAt/decidedBy both set, planModelId null (the
		// producing turn had no explicit model id).
		decidedAt := createdAt.Add(time.Hour)
		decidedBy := testSessionID
		roundTrip(t, sch, restdtos.Plan{
			Id:          testSandboxID,
			SessionId:   testSessionID,
			Version:     2,
			Status:      restdtos.PlanStatusApproved,
			PlanModelId: nil,
			CreatedAt:   createdAt,
			DecidedAt:   &decidedAt,
			DecidedBy:   restdtos.PlanDecidedBy(&decidedBy),
		})
	})
}

func TestListPlansResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ListPlansResponse")

	createdAt := time.Date(2026, 7, 26, 9, 0, 0, 0, time.UTC)
	roundTrip(t, sch, restdtos.ListPlansResponse{
		Plans: []restdtos.Plan{
			{
				Id:          testSessionID,
				SessionId:   testSandboxID,
				Version:     1,
				Status:      restdtos.PlanStatusSuperseded,
				PlanModelId: nil,
				CreatedAt:   createdAt,
				DecidedAt:   nil,
				DecidedBy:   nil,
			},
		},
	})
}

func TestPlanActionResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/PlanActionResponse")

	t.Run("Approved", func(t *testing.T) {
		turnID := testSandboxID
		roundTrip(t, sch, restdtos.PlanActionResponse{
			PlanId: testSessionID,
			Status: restdtos.PlanActionResponseStatusApproved,
			TurnId: restdtos.PlanActionResponseTurnId(&turnID),
		})
	})

	t.Run("Rejected", func(t *testing.T) {
		// RejectPlan never dispatches a new turn -- turnId is present but
		// null, matching this DTO's own "required key, nullable value"
		// convention (never omitted, per this schema's own top-level
		// nullability note).
		roundTrip(t, sch, restdtos.PlanActionResponse{
			PlanId: testSessionID,
			Status: restdtos.PlanActionResponseStatusRejected,
			TurnId: nil,
		})
	})
}

// TestMintUploadRequestRoundTrip covers §8.6's (§28.4/§28.5) upload-mint
// request DTO -- review-fix coverage addition (FIX H): this file had ZERO
// round-trip coverage for any of the three upload DTOs before this batch.
func TestMintUploadRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/MintUploadRequest")

	roundTrip(t, sch, restdtos.MintUploadRequest{
		Filename:    "spec.pdf",
		ContentType: "application/pdf",
		SizeBytes:   4096,
	})
}

// TestMintUploadResponseRoundTrip covers the 201 response to a mint
// request: a presigned PUT URL, its own expiry, and the exact headers the
// uploader must send (§28.4).
func TestMintUploadResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/MintUploadResponse")

	expiresAt := time.Date(2026, 7, 15, 9, 15, 0, 0, time.UTC)
	roundTrip(t, sch, restdtos.MintUploadResponse{
		UploadId:  testUploadID,
		PutUrl:    "https://objstore.example.com/bucket/sessions/" + testSessionID + "/uploads/" + testUploadID,
		Headers:   restdtos.MintUploadResponseHeaders{"Content-Type": "application/pdf"},
		ExpiresAt: expiresAt,
	})
}

// TestConfirmUploadResponseRoundTrip covers both terminal outcomes confirm
// can report (§28.4/§28.6) -- crucially including the explicit-NULL
// failureReason case: the schema publishes failureReason as a REQUIRED key
// whose value type is ["string","null"], so an accidental `omitempty` added
// to ConfirmUploadResponse.FailureReason's own struct tag would silently
// drop the key entirely on the ready path and violate that contract without
// this test ever failing loudly if it only ever exercised the non-null
// case.
func TestConfirmUploadResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ConfirmUploadResponse")

	t.Run("ReadyWithExplicitNullFailureReason", func(t *testing.T) {
		roundTrip(t, sch, restdtos.ConfirmUploadResponse{
			Status:        restdtos.ConfirmUploadResponseStatusReady,
			FailureReason: nil,
		})
	})

	t.Run("FailedWithReason", func(t *testing.T) {
		roundTrip(t, sch, restdtos.ConfirmUploadResponse{
			Status:        restdtos.ConfirmUploadResponseStatusFailed,
			FailureReason: &restdtos.ConfirmUploadResponseFailureReason{Value: "verification_failed"},
		})
	})
}

// TestDecisionInboxItemRoundTrip (§16) covers all four kinds --
// each exercising a DIFFERENT subset of the object's many kind-conditional
// nullable fields, so an accidental omitempty on any one of them (this
// object has more required-but-nullable fields than any other DTO in this
// schema) would fail loudly rather than only in whichever kind's own test
// case happens to leave that field non-null.
func TestDecisionInboxItemRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/DecisionInboxItem")

	enteredQueueAt := time.Date(2026, 8, 5, 10, 0, 0, 0, time.UTC)

	t.Run("ReadyToMerge", func(t *testing.T) {
		repo := "acme/widgets"
		prNumber := 1204
		htmlURL := "https://github.com/acme/widgets/pull/1204"
		headSHA := "abc123"
		riskLabel := "review:low-risk"
		ciGreen := true
		findings := 0
		isHandoff := false
		hasApprovingReview := true
		hasChangesRequested := false
		roundTrip(t, sch, restdtos.DecisionInboxItem{
			Kind:                   restdtos.DecisionInboxItemKindReadyToMerge,
			Title:                  "scheduler: exponential backoff on recovery sweep",
			EnteredQueueAt:         enteredQueueAt,
			AgeSeconds:             7200,
			Stale:                  false,
			RepoFullName:           &repo,
			PrNumber:               &prNumber,
			HtmlUrl:                &htmlURL,
			HeadSha:                &headSHA,
			ProvenanceKind:         &restdtos.DecisionInboxItemProvenanceKind{Value: "codeowners"},
			ProvenanceRepoFullName: nil,
			ProvenancePattern:      strPtr("internal/app/scheduler/**"),
			RiskLabel:              &riskLabel,
			CiGreen:                &ciGreen,
			Findings:               &findings,
			IsHandoff:              &isHandoff,
			HasApprovingReview:     &hasApprovingReview,
			// hasChangesRequested:
			// false here -- this row is ready_to_merge, which could never
			// legitimately coexist with a true value (RevalidateForMerge
			// hard-blocks the merge on it) -- see the
			// AwaitingApprovalHandoffPR case immediately below for a
			// PR-shaped row that DOES round-trip a true value.
			HasChangesRequested: &hasChangesRequested,
			PlanId:              nil,
			SessionId:           nil,
			FailureReason:       nil,
			AutomationId:        nil,
			ArtifactSummary:     nil,
			OutboxId:            nil,
			OutboxKind:          nil,
			LastError:           nil,
			// unmetCriteria (technical plan §21.2): [] exactly on a ready
			// row, round-tripped as an empty list, never as an absent key.
			UnmetCriteria: &restdtos.DecisionInboxItemUnmetCriteria{},
		})
	})

	// NeedsReviewListsWhatRemains (technical plan §21.2): unmetCriteria
	// with a required check named in its subject, CI still running, and
	// the verdict's class an acceptance waived.
	t.Run("NeedsReviewListsWhatRemains", func(t *testing.T) {
		repo := "acme/widgets"
		prNumber := 1206
		htmlURL := "https://github.com/acme/widgets/pull/1206"
		headSHA := "abc125"
		ciGreen := false
		findings := 0
		isHandoff := false
		hasApprovingReview := false
		hasChangesRequested := false
		isRelease := false
		mergeableIfRequiredChecksPass := false
		roundTrip(t, sch, restdtos.DecisionInboxItem{
			Kind:                          restdtos.DecisionInboxItemKindNeedsReview,
			Title:                         "scheduler: cap the recovery sweep",
			EnteredQueueAt:                enteredQueueAt,
			AgeSeconds:                    300,
			RepoFullName:                  &repo,
			PrNumber:                      &prNumber,
			HtmlUrl:                       &htmlURL,
			HeadSha:                       &headSHA,
			ProvenanceKind:                &restdtos.DecisionInboxItemProvenanceKind{Value: "assigned_directly"},
			CiGreen:                       &ciGreen,
			Findings:                      &findings,
			IsHandoff:                     &isHandoff,
			HasApprovingReview:            &hasApprovingReview,
			HasChangesRequested:           &hasChangesRequested,
			IsRelease:                     &isRelease,
			MergeableIfRequiredChecksPass: &mergeableIfRequiredChecksPass,
			UnmetCriteria: &restdtos.DecisionInboxItemUnmetCriteria{
				{Criterion: restdtos.MergeCriterionCriterionRequiredCheck, Kind: restdtos.MergeCriterionKindWaiting, Subject: strPtr("ci/build"), Reason: `required check "ci/build" has not reported at the current head`},
				{Criterion: restdtos.MergeCriterionCriterionCi, Kind: restdtos.MergeCriterionKindWaiting, Reason: "CI is still running at the current head"},
				{Criterion: restdtos.MergeCriterionCriterionShippable, Kind: restdtos.MergeCriterionKindReview, Reason: "the verdict's shippable classification is not auto", Waived: true},
			},
		})
	})

	// NeedsReviewMergeableIfRequiredChecksPass (technical plan §21.2): with
	// GitHub outbound off the inbox reads no base's required checks, so a
	// row that meets everything else stays needs_review and says Merge is
	// still offered.
	t.Run("NeedsReviewMergeableIfRequiredChecksPass", func(t *testing.T) {
		repo := "acme/widgets"
		prNumber := 1205
		htmlURL := "https://github.com/acme/widgets/pull/1205"
		headSHA := "abc124"
		ciGreen := true
		findings := 0
		isHandoff := false
		hasApprovingReview := false
		hasChangesRequested := false
		isRelease := false
		mergeableIfRequiredChecksPass := true
		roundTrip(t, sch, restdtos.DecisionInboxItem{
			Kind:                          restdtos.DecisionInboxItemKindNeedsReview,
			Title:                         "scheduler: jitter the recovery sweep",
			EnteredQueueAt:                enteredQueueAt,
			AgeSeconds:                    600,
			Stale:                         false,
			RepoFullName:                  &repo,
			PrNumber:                      &prNumber,
			HtmlUrl:                       &htmlURL,
			HeadSha:                       &headSHA,
			ProvenanceKind:                &restdtos.DecisionInboxItemProvenanceKind{Value: "codeowners"},
			ProvenancePattern:             strPtr("internal/app/scheduler/**"),
			CiGreen:                       &ciGreen,
			Findings:                      &findings,
			IsHandoff:                     &isHandoff,
			HasApprovingReview:            &hasApprovingReview,
			HasChangesRequested:           &hasChangesRequested,
			IsRelease:                     &isRelease,
			MergeableIfRequiredChecksPass: &mergeableIfRequiredChecksPass,
		})
	})

	// AwaitingApprovalHandoffPR covers the OTHER
	// PR-shaped kind=awaiting_approval sub-case a plain plan row (below)
	// does not: a handoff-labeled PR rides awaiting_approval instead of
	// an ordinary code-review kind, but is still a PR row -- ciGreen/
	// findings/isHandoff/hasApprovingReview (and repoFullName/
	// provenanceKind/etc.) must all still be populated here, never nulled
	// out just because Kind isn't ready_to_merge/needs_review.
	t.Run("AwaitingApprovalHandoffPR", func(t *testing.T) {
		repo := "acme/widgets"
		prNumber := 1300
		htmlURL := "https://github.com/acme/widgets/pull/1300"
		headSHA := "def456"
		riskLabel := "review:medium-risk"
		ciGreen := true
		findings := 0
		isHandoff := true
		hasApprovingReview := false
		// hasChangesRequested TRUE here (second
		// round) -- the one PR-shaped kind=awaiting_approval case in this
		// test that round-trips a true value, proving marshal/unmarshal of
		// a REAL non-null payload for this new field, not merely a null
		// passthrough (which json.Marshal would produce for this
		// no-omitempty field regardless of whether any test ever set it).
		hasChangesRequested := true
		roundTrip(t, sch, restdtos.DecisionInboxItem{
			Kind:                   restdtos.DecisionInboxItemKindAwaitingApproval,
			Title:                  "prototype: self-serve export flow",
			EnteredQueueAt:         enteredQueueAt,
			AgeSeconds:             3600,
			Stale:                  false,
			RepoFullName:           &repo,
			PrNumber:               &prNumber,
			HtmlUrl:                &htmlURL,
			HeadSha:                &headSHA,
			ProvenanceKind:         &restdtos.DecisionInboxItemProvenanceKind{Value: "assigned_directly"},
			ProvenanceRepoFullName: nil,
			ProvenancePattern:      nil,
			RiskLabel:              &riskLabel,
			CiGreen:                &ciGreen,
			Findings:               &findings,
			IsHandoff:              &isHandoff,
			HasApprovingReview:     &hasApprovingReview,
			HasChangesRequested:    &hasChangesRequested,
			PlanId:                 nil,
			SessionId:              nil,
			FailureReason:          nil,
			AutomationId:           nil,
			ArtifactSummary:        nil,
			OutboxId:               nil,
			OutboxKind:             nil,
			LastError:              nil,
		})
	})

	t.Run("AwaitingApprovalPlan", func(t *testing.T) {
		planID := testSessionID
		sessionID := testSessionID
		roundTrip(t, sch, restdtos.DecisionInboxItem{
			Kind:                   restdtos.DecisionInboxItemKindAwaitingApproval,
			Title:                  "Migrate secrets to per-automation scope",
			EnteredQueueAt:         enteredQueueAt,
			AgeSeconds:             1200,
			Stale:                  false,
			RepoFullName:           nil,
			PrNumber:               nil,
			HtmlUrl:                nil,
			HeadSha:                nil,
			ProvenanceKind:         nil,
			ProvenanceRepoFullName: nil,
			ProvenancePattern:      nil,
			RiskLabel:              nil,
			CiGreen:                nil,
			Findings:               nil,
			IsHandoff:              nil,
			HasApprovingReview:     nil,
			PlanId:                 &planID,
			SessionId:              &sessionID,
			FailureReason:          nil,
			AutomationId:           nil,
			ArtifactSummary:        nil,
			OutboxId:               nil,
			OutboxKind:             nil,
			LastError:              nil,
		})
	})

	t.Run("NeedsAttentionFailedSession", func(t *testing.T) {
		sessionID := testSessionID
		failureReason := "timeout"
		roundTrip(t, sch, restdtos.DecisionInboxItem{
			Kind:                   restdtos.DecisionInboxItemKindNeedsAttention,
			Title:                  "Add e2e coverage for plan mode",
			EnteredQueueAt:         enteredQueueAt,
			AgeSeconds:             10800,
			Stale:                  false,
			RepoFullName:           nil,
			PrNumber:               nil,
			HtmlUrl:                nil,
			HeadSha:                nil,
			ProvenanceKind:         nil,
			ProvenanceRepoFullName: nil,
			ProvenancePattern:      nil,
			RiskLabel:              nil,
			CiGreen:                nil,
			Findings:               nil,
			IsHandoff:              nil,
			HasApprovingReview:     nil,
			PlanId:                 nil,
			SessionId:              &sessionID,
			FailureReason:          &failureReason,
			AutomationId:           nil,
			ArtifactSummary:        nil,
			OutboxId:               nil,
			OutboxKind:             nil,
			LastError:              nil,
		})
	})

	t.Run("NeedsAttentionDeadLetterOutbox", func(t *testing.T) {
		outboxID := testSessionID
		outboxKind := "slack_plan_approval"
		lastError := "notifier: permanent failure"
		roundTrip(t, sch, restdtos.DecisionInboxItem{
			Kind:                   restdtos.DecisionInboxItemKindNeedsAttention,
			Title:                  "outbox delivery: slack_plan_approval",
			EnteredQueueAt:         enteredQueueAt,
			AgeSeconds:             300,
			Stale:                  true,
			RepoFullName:           nil,
			PrNumber:               nil,
			HtmlUrl:                nil,
			HeadSha:                nil,
			ProvenanceKind:         nil,
			ProvenanceRepoFullName: nil,
			ProvenancePattern:      nil,
			RiskLabel:              nil,
			CiGreen:                nil,
			Findings:               nil,
			IsHandoff:              nil,
			HasApprovingReview:     nil,
			PlanId:                 nil,
			SessionId:              nil,
			FailureReason:          nil,
			AutomationId:           nil,
			ArtifactSummary:        nil,
			OutboxId:               &outboxID,
			OutboxKind:             &outboxKind,
			LastError:              &lastError,
		})
	})
}

// TestListDecisionInboxResponseRoundTrip covers both the "actor has a
// linked GitHub identity" (scmAsOf/decisionLatency populated) and "no
// linked identity, no decisions yet" (both explicit-null) cases -- the
// SAME "not yet computed sentinel, distinct from a real zero" discipline
// ConfirmUploadResponse's own round-trip test above already calls out.
func TestListDecisionInboxResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ListDecisionInboxResponse")

	t.Run("Populated", func(t *testing.T) {
		scmAsOf := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
		median := 11520.0 // 3.2h in seconds
		roundTrip(t, sch, restdtos.ListDecisionInboxResponse{
			Items:                        []restdtos.DecisionInboxItem{},
			HeldWorkflowAdvances:         []restdtos.DecisionInboxHeldWorkflowAdvance{},
			ScmAsOf:                      &scmAsOf,
			ScmFetchFailed:               false,
			DecisionLatencyMedianSeconds: &median,
			DecisionLatencySampleSize:    12,
			DecisionLatencyComputed:      true,
		})
	})

	// GitHubOutboundOff: the inbox reads no base branch's required checks
	// (technical plan §21.2) -- a configuration, carried beside a complete,
	// undegraded fetch.
	t.Run("GitHubOutboundOff", func(t *testing.T) {
		scmAsOf := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
		roundTrip(t, sch, restdtos.ListDecisionInboxResponse{
			Items:                        []restdtos.DecisionInboxItem{},
			HeldWorkflowAdvances:         []restdtos.DecisionInboxHeldWorkflowAdvance{},
			ScmAsOf:                      &scmAsOf,
			ScmFetchFailed:               false,
			RequiredChecksNotRead:        true,
			DecisionLatencyMedianSeconds: nil,
			DecisionLatencySampleSize:    0,
			DecisionLatencyComputed:      false,
		})
	})

	t.Run("NoGitHubIdentityNoDecisionsYet", func(t *testing.T) {
		roundTrip(t, sch, restdtos.ListDecisionInboxResponse{
			Items:                        []restdtos.DecisionInboxItem{},
			HeldWorkflowAdvances:         []restdtos.DecisionInboxHeldWorkflowAdvance{},
			ScmAsOf:                      nil,
			ScmFetchFailed:               false,
			DecisionLatencyMedianSeconds: nil,
			DecisionLatencySampleSize:    0,
			DecisionLatencyComputed:      false,
		})
	})

	// GitHubLinkedButFetchFailed is the THIRD
	// state scmAsOf==null alone could not previously distinguish: a
	// linked identity exists, but the live PR fetch itself failed (a
	// revoked token, a GitHub incident, a timeout) -- scmAsOf stays null
	// (no successful fetch instant exists), but scmFetchFailed=true tells
	// a client this was an outage, never "no GitHub linked".
	t.Run("GitHubLinkedButFetchFailed", func(t *testing.T) {
		roundTrip(t, sch, restdtos.ListDecisionInboxResponse{
			Items:                        []restdtos.DecisionInboxItem{},
			HeldWorkflowAdvances:         []restdtos.DecisionInboxHeldWorkflowAdvance{},
			ScmAsOf:                      nil,
			ScmFetchFailed:               true,
			DecisionLatencyMedianSeconds: nil,
			DecisionLatencySampleSize:    0,
			DecisionLatencyComputed:      false,
		})
	})

	// PartialReadStillHasARealAsOf (second
	// round) is a FOURTH state, distinct from GitHubLinkedButFetchFailed
	// above: scmAsOf non-null AND scmFetchFailed true, together -- a
	// truncated/partial GitHub read (one discovery query failed while the
	// other still returned real data) or a per-PR §17 exclusion-check
	// error still produces a genuine, honest as-of instant for whatever
	// WAS fetched, while also flagging the overall picture incomplete.
	// This field's own previous doc comment claimed scmAsOf non-null and
	// scmFetchFailed true were mutually exclusive -- this case proves the
	// wire contract itself has no such constraint (and never should),
	// exercising the ONE combination the previous doc comment's own
	// claim, if it had been schema-enforced, would have made illegal.
	t.Run("PartialReadStillHasARealAsOf", func(t *testing.T) {
		scmAsOf := time.Date(2026, 8, 7, 12, 0, 0, 0, time.UTC)
		roundTrip(t, sch, restdtos.ListDecisionInboxResponse{
			Items:                        []restdtos.DecisionInboxItem{},
			HeldWorkflowAdvances:         []restdtos.DecisionInboxHeldWorkflowAdvance{},
			ScmAsOf:                      &scmAsOf,
			ScmFetchFailed:               true,
			DecisionLatencyMedianSeconds: nil,
			DecisionLatencySampleSize:    0,
			DecisionLatencyComputed:      false,
		})
	})

	// Frozen (technical plan §40.2): the freeze every role's banner shows,
	// and one workflow advance it holds.
	t.Run("Frozen", func(t *testing.T) {
		frozenAt := time.Date(2026, 10, 7, 9, 30, 0, 0, time.UTC)
		heldAt := time.Date(2026, 10, 7, 9, 45, 0, 0, time.UTC)
		by, name, reason := "7d1f2a3b-4c5d-4e6f-8a7b-9c0d1e2f3a4b", "Ada Admin", "an incident: hold every automatic action"
		roundTrip(t, sch, restdtos.ListDecisionInboxResponse{
			Items: []restdtos.DecisionInboxItem{},
			AutonomyFreeze: restdtos.AutonomyFreeze{
				Frozen: true, FrozenAt: &frozenAt, FrozenByUserId: &by, FrozenByDisplayName: &name, Reason: &reason,
			},
			HeldWorkflowAdvances: []restdtos.DecisionInboxHeldWorkflowAdvance{{
				WorkflowRunId: "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", SessionId: "2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e",
				SessionTitle: nil, WorkflowName: "review then fix", HeldAt: heldAt,
			}},
			HeldWorkflowAdvancesTotal:    130,
			DecisionLatencyMedianSeconds: nil,
		})
	})

	// FreezeUnread: the freeze could not be read, so autonomyFreeze reads
	// not frozen only for want of a read -- the flag tells a client so.
	t.Run("FreezeUnread", func(t *testing.T) {
		roundTrip(t, sch, restdtos.ListDecisionInboxResponse{
			Items:                []restdtos.DecisionInboxItem{},
			AutonomyFreezeUnread: true,
			HeldWorkflowAdvances: []restdtos.DecisionInboxHeldWorkflowAdvance{},
		})
	})
}

// TestAutonomyFreezeRoundTrip (technical plan §40.2): the body of the three
// autonomy routes, frozen with its who, when and why, and not frozen with
// all four null.
func TestAutonomyFreezeRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/AutonomyFreeze")

	t.Run("Frozen", func(t *testing.T) {
		frozenAt := time.Date(2026, 10, 7, 9, 30, 0, 0, time.UTC)
		by, name, reason := "7d1f2a3b-4c5d-4e6f-8a7b-9c0d1e2f3a4b", "Ada Admin", "an incident: hold every automatic action"
		roundTrip(t, sch, restdtos.AutonomyFreeze{Frozen: true, FrozenAt: &frozenAt, FrozenByUserId: &by, FrozenByDisplayName: &name, Reason: &reason})
	})
	t.Run("FrozenByADeletedUser", func(t *testing.T) {
		frozenAt := time.Date(2026, 10, 7, 9, 30, 0, 0, time.UTC)
		reason := "an incident"
		roundTrip(t, sch, restdtos.AutonomyFreeze{Frozen: true, FrozenAt: &frozenAt, Reason: &reason})
	})
	t.Run("NotFrozen", func(t *testing.T) {
		roundTrip(t, sch, restdtos.AutonomyFreeze{})
	})
	t.Run("EveryFieldRequired", func(t *testing.T) {
		if err := validateJSON(t, sch, []byte(`{"frozen":false}`)); err == nil {
			t.Fatal("a body naming only frozen validated, want the four freeze fields required")
		}
	})
}

// TestFreezeAutonomyRequestRoundTrip: the freeze route's body; an empty
// reason is refused by the schema itself (minLength 1).
func TestFreezeAutonomyRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/FreezeAutonomyRequest")

	roundTrip(t, sch, restdtos.FreezeAutonomyRequest{Reason: "an incident: hold every automatic action"})
	for _, body := range []string{`{}`, `{"reason":""}`, `{"reason":"x","extra":1}`} {
		if err := validateJSON(t, sch, []byte(body)); err == nil {
			t.Errorf("%s validated, want it refused", body)
		}
	}
}

func TestMergePullRequestRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/MergePullRequestRequest")

	roundTrip(t, sch, restdtos.MergePullRequestRequest{
		RepoFullName: "acme/widgets",
		PrNumber:     1204,
	})
}

func TestMergePullRequestResponseRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/MergePullRequestResponse")

	roundTrip(t, sch, restdtos.MergePullRequestResponse{
		Merged:         true,
		MergeCommitSha: "merged-sha-123",
		Message:        "Pull Request successfully merged",
	})
}

// TestRepoSettingsRoundTrip covers §21's own (§21.1/§21.2) extension
// of this DTO -- two variants, mirroring this file's own established
// "one t.Run per distinct nullable-field combination" discipline
// (TestDecisionInboxItemRoundTrip's own doc comment): a repo with every
// §21.2 field configured, and a freshly-created repo with none of them
// configured yet (nil/zero-valued), so an accidental omitempty on any
// ONE of the new nullable fields fails loudly regardless of which
// variant happens to exercise it.
func TestRepoSettingsRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/RepoSettings")

	t.Run("FullyConfigured", func(t *testing.T) {
		maxFiles := 20
		tags := restdtos.RepoSettingsSensitiveBlastRadiusTags{
			restdtos.RepoSettingsSensitiveBlastRadiusTagsElemAuth,
			restdtos.RepoSettingsSensitiveBlastRadiusTagsElemMigrations,
		}
		percent := 12.5
		spendCap := 25.5
		roundTrip(t, sch, restdtos.RepoSettings{
			RepoFullName:               "acme/widgets",
			BlockOnHighRisk:            true,
			SentinelAutofixEnabled:     false,
			AutoMergeEnabled:           true,
			MaxAutoApproveFilesChanged: &maxFiles,
			SensitiveBlastRadiusTags:   &tags,
			ContradictionRateComputed:  true,
			ContradictionRatePercent:   &percent,
			ContradictionSampleSize:    8,
			SessionSpendCapUsd:         &spendCap,
		})
	})

	t.Run("NotYetConfigured", func(t *testing.T) {
		roundTrip(t, sch, restdtos.RepoSettings{
			RepoFullName:               "acme/never-configured",
			BlockOnHighRisk:            false,
			SentinelAutofixEnabled:     false,
			AutoMergeEnabled:           false,
			MaxAutoApproveFilesChanged: nil,
			SensitiveBlastRadiusTags:   nil,
			ContradictionRateComputed:  false,
			ContradictionRatePercent:   nil,
			ContradictionSampleSize:    0,
			SessionSpendCapUsd:         nil,
		})
	})

	// §40.1: sessionSpendCapUsd is required and nullable -- a body that
	// leaves it out is refused, so a client never reads a missing cap as
	// "no cap".
	t.Run("SessionSpendCapRequired", func(t *testing.T) {
		body := []byte(`{"repoFullName":"acme/widgets","blockOnHighRisk":false,"sentinelAutofixEnabled":false,"autoMergeEnabled":false,` +
			`"maxAutoApproveFilesChanged":null,"sensitiveBlastRadiusTags":null,"contradictionRateComputed":false,"contradictionRatePercent":null,` +
			`"contradictionSampleSize":0,"autoRetriggerReviewEnabled":false,"descriptionAutofixEnabled":false,"reviewDepthMode":null,` +
			`"reviewDepthDeepPaths":null,"reviewCostBudgetLightUsd":null,"reviewCostBudgetDeepUsd":null}`)
		if err := validateJSON(t, sch, body); err == nil {
			t.Fatal("a RepoSettings without sessionSpendCapUsd validated, want it required")
		}
	})
}

// TestUpdateSessionSpendCapRequestRoundTrip: the body of both session spend
// cap routes (§40.1) -- a cap, or null to clear it; capUsd is required, so
// an empty body never clears a cap by accident.
func TestUpdateSessionSpendCapRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/UpdateSessionSpendCapRequest")

	t.Run("Set", func(t *testing.T) {
		limit := 25.5
		roundTrip(t, sch, restdtos.UpdateSessionSpendCapRequest{CapUsd: &limit})
	})
	t.Run("Cleared", func(t *testing.T) {
		roundTrip(t, sch, restdtos.UpdateSessionSpendCapRequest{CapUsd: nil})
	})
	t.Run("Refused", func(t *testing.T) {
		for _, body := range []string{`{}`, `{"capUsd":"25"}`, `{"capUsd":25,"extra":1}`} {
			if err := validateJSON(t, sch, []byte(body)); err == nil {
				t.Errorf("%s validated, want it refused", body)
			}
		}
	})
}

func TestUpdateAutoApprovalSettingsRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/UpdateAutoApprovalSettingsRequest")

	t.Run("Configured", func(t *testing.T) {
		maxFiles := 15
		tags := restdtos.UpdateAutoApprovalSettingsRequestSensitiveBlastRadiusTags{
			restdtos.UpdateAutoApprovalSettingsRequestSensitiveBlastRadiusTagsElemSecrets,
		}
		roundTrip(t, sch, restdtos.UpdateAutoApprovalSettingsRequest{
			MaxAutoApproveFilesChanged: &maxFiles,
			SensitiveBlastRadiusTags:   &tags,
		})
	})

	t.Run("ClearedToDefault", func(t *testing.T) {
		roundTrip(t, sch, restdtos.UpdateAutoApprovalSettingsRequest{
			MaxAutoApproveFilesChanged: nil,
			SensitiveBlastRadiusTags:   nil,
		})
	})
}

func TestUpdateAutoMergeToggleRequestRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/UpdateAutoMergeToggleRequest")

	roundTrip(t, sch, restdtos.UpdateAutoMergeToggleRequest{Enabled: true})
	roundTrip(t, sch, restdtos.UpdateAutoMergeToggleRequest{Enabled: false})
}

func TestReviewAnalyticsRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ReviewAnalytics")

	t.Run("NothingComputedYet", func(t *testing.T) {
		roundTrip(t, sch, restdtos.ReviewAnalytics{
			RepoFullName:            "acme/brand-new",
			TimeseriesComputed:      false,
			Timeseries:              nil,
			TopRiskDriversComputed:  false,
			TopRiskDrivers:          nil,
			FindingOutcomesComputed: false,
			FindingOutcomes:         nil,
		})
	})

	t.Run("FullyComputed", func(t *testing.T) {
		day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		series := restdtos.ReviewAnalyticsTimeseries{
			{Day: day, AutoCount: 3, NeedsHumanCount: 1, BlockCount: 0},
		}
		drivers := restdtos.ReviewAnalyticsTopRiskDrivers{
			{Tag: restdtos.ReviewAnalyticsTagCountTagAuth, Count: 2},
			{Tag: restdtos.ReviewAnalyticsTagCountTagMigrations, Count: 1},
		}
		outcomes := restdtos.ReviewAnalyticsFindingOutcomes{
			{Status: restdtos.ReviewAnalyticsFindingStatusCountStatusOpen, Count: 4},
			{Status: restdtos.ReviewAnalyticsFindingStatusCountStatusRebutted, Count: 2},
		}
		// §26.6's amendment: the per-source breakdown, an unverified
		// counter-review addition counted in a bucket of its own.
		bySource := restdtos.ReviewAnalyticsFindingOutcomesBySource{
			{Source: "primary", Status: restdtos.ReviewAnalyticsFindingSourceCountStatusOpen, Count: 3},
			{Source: "counter_review", Status: restdtos.ReviewAnalyticsFindingSourceCountStatusRebutted, Count: 2},
			{Source: "counter_review_unverified", Status: restdtos.ReviewAnalyticsFindingSourceCountStatusOpen, Count: 1},
		}
		roundTrip(t, sch, restdtos.ReviewAnalytics{
			RepoFullName:            "acme/widgets",
			TimeseriesComputed:      true,
			Timeseries:              &series,
			TopRiskDriversComputed:  true,
			TopRiskDrivers:          &drivers,
			FindingOutcomesComputed: true,
			FindingOutcomes:         &outcomes,
			FindingOutcomesBySource: &bySource,
		})
	})

	// The one sentinel-vs-real-zero case unique to this DTO (§21.1):
	// verdicts exist in the window (timeseriesComputed=true, a real
	// bucket present) but NONE tagged a BlastRadius risk driver --
	// topRiskDriversComputed=true with a genuinely EMPTY (but non-nil)
	// array, never confused with the topRiskDriversComputed=false "no
	// data at all" case above (which is nil, not merely empty).
	t.Run("VerdictsExistButNoRiskDriversTagged", func(t *testing.T) {
		day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		series := restdtos.ReviewAnalyticsTimeseries{{Day: day, AutoCount: 1, NeedsHumanCount: 0, BlockCount: 0}}
		emptyDrivers := restdtos.ReviewAnalyticsTopRiskDrivers{}
		roundTrip(t, sch, restdtos.ReviewAnalytics{
			RepoFullName:            "acme/quiet-week",
			TimeseriesComputed:      true,
			Timeseries:              &series,
			TopRiskDriversComputed:  true,
			TopRiskDrivers:          &emptyDrivers,
			FindingOutcomesComputed: false,
			FindingOutcomes:         nil,
		})
	})
}

func strPtr(s string) *string { return &s }

// TestAutomationRoundTrip covers the DTO that carries the schema's only
// nullable, non-enum date-time property today (`lastRunAt`).
//
// The PopulatedLastRunAt subtest is the regression test for the codegen
// defect ./tools/contractspatch was written to fix: go-jsonschema v0.23
// emitted a DEFINED pointer type for such a property
// (`type AutomationLastRunAt *time.Time`), whose method set is empty and
// cannot be extended (Go rejects a pointer receiver base type outright), so
// encoding/json never dispatched to time.Time.UnmarshalJSON and decoding any
// non-null timestamp failed with "cannot unmarshal string into Go struct
// field Plain.lastRunAt of type time.Time". contractspatch rewrote the
// declaration to an ALIAS (`type AutomationLastRunAt = *time.Time`); since
// v0.24 the generator types the field as *time.Time itself. Either way the
// populated value must decode, which is what this subtest pins.
//
// The two subtests are deliberately paired: a JSON null needs no method
// dispatch to leave a pointer nil, so NullLastRunAt passed throughout the
// defect's whole lifetime. Only a REAL populated value exercises the broken
// path -- which is exactly why nothing caught this before.
func TestAutomationRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/Automation")

	createdAt := time.Date(2026, 7, 26, 9, 0, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 7, 27, 11, 15, 0, 0, time.UTC)
	prompt := "Triage the overnight CI failures."
	createdBy := testSessionID
	branch := "main"
	// repos has minItems: 1 -- an automation always fans out over at least
	// one repo, so every fixture here carries a real entry.
	repos := []restdtos.AutomationReposElem{{
		Name:   "narvi",
		Url:    "https://github.com/narvidev/narvi.git",
		Branch: restdtos.AutomationReposElemBranch(&branch),
	}}

	t.Run("PopulatedLastRunAt", func(t *testing.T) {
		lastRunAt := time.Date(2026, 7, 27, 11, 14, 30, 0, time.UTC)
		spendCap := 40.0
		artifactSummary := "Closed 2 flaky-test findings."
		roundTrip(t, sch, restdtos.Automation{
			Id:                    testSessionID,
			Name:                  "overnight-ci-triage",
			Prompt:                restdtos.AutomationPrompt(&prompt),
			Repos:                 repos,
			Status:                restdtos.AutomationStatusActive,
			ConsecutiveFailures:   0,
			CreatedBy:             restdtos.AutomationCreatedBy(&createdBy),
			CreatedAt:             createdAt,
			UpdatedAt:             updatedAt,
			TriggerType:           restdtos.AutomationTriggerTypeCron,
			TriggerConfig:         json.RawMessage(`{"schedule":"0 3 * * *"}`),
			SandboxPathScope:      nil,
			SandboxMockConfigured: false,
			SandboxContractsPath:  nil,
			EnvVars:               []restdtos.AutomationEnvVarElem{},
			LastRunAt:             &lastRunAt,
			LastRunStatus:         &restdtos.AutomationLastRunStatus{Value: "succeeded"},
			ArtifactSummary:       restdtos.AutomationArtifactSummary(&artifactSummary),
			// §40.1: a cap the automation sets for every session it creates.
			SessionSpendCapUsd: restdtos.AutomationSessionSpendCapUsd(&spendCap),
			// §45.3: the runtime every run launches on, required.
			Runtime: "pi",
		})
	})

	t.Run("NullLastRunAt", func(t *testing.T) {
		// Never run yet: lastRunAt/lastRunStatus/artifactSummary are all
		// null together (the schema's own "Null until lastRunAt is first
		// set"). This shape decoded correctly even before the fix.
		roundTrip(t, sch, restdtos.Automation{
			Id:                    testSandboxID,
			Name:                  "never-run-yet",
			Prompt:                restdtos.AutomationPrompt(&prompt),
			Repos:                 repos,
			Status:                restdtos.AutomationStatusActive,
			ConsecutiveFailures:   0,
			CreatedBy:             nil,
			CreatedAt:             createdAt,
			UpdatedAt:             createdAt,
			TriggerType:           restdtos.AutomationTriggerTypeManual,
			TriggerConfig:         json.RawMessage(`{}`),
			SandboxPathScope:      nil,
			SandboxMockConfigured: false,
			SandboxContractsPath:  nil,
			EnvVars:               []restdtos.AutomationEnvVarElem{},
			LastRunAt:             nil,
			// A nil *AutomationLastRunStatus and a wrapper holding a nil
			// Value both marshal to JSON null, but only nil survives the
			// round trip unchanged: encoding/json nils the pointer for a
			// null rather than dispatching to the wrapper's UnmarshalJSON.
			LastRunStatus:   nil,
			ArtifactSummary: nil,
			Runtime:         "opencode",
		})
	})

	// §40.1: sessionSpendCapUsd is required and nullable -- an automation
	// with no cap of its own is sent with null, never without the key, so a
	// client never reads a missing cap as "no cap". The schema and the Go
	// decoder both refuse a body that leaves it out.
	t.Run("SessionSpendCapRequired", func(t *testing.T) {
		full, err := json.Marshal(restdtos.Automation{
			Id:                    testSandboxID,
			Name:                  "no-cap",
			Repos:                 repos,
			Status:                restdtos.AutomationStatusActive,
			CreatedAt:             createdAt,
			UpdatedAt:             createdAt,
			TriggerType:           restdtos.AutomationTriggerTypeManual,
			TriggerConfig:         json.RawMessage(`{}`),
			EnvVars:               []restdtos.AutomationEnvVarElem{},
			SandboxMockConfigured: false,
			Runtime:               "opencode",
		})
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(full, &body); err != nil {
			t.Fatal(err)
		}
		if string(body["sessionSpendCapUsd"]) != "null" {
			t.Fatalf("an automation with no cap marshals sessionSpendCapUsd as %s, want null", body["sessionSpendCapUsd"])
		}
		if err := validateJSON(t, sch, full); err != nil {
			t.Fatalf("the whole body is refused: %v", err)
		}
		delete(body, "sessionSpendCapUsd")
		without, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateJSON(t, sch, without); err == nil {
			t.Fatal("an Automation without sessionSpendCapUsd validated, want it required")
		}
		var decoded restdtos.Automation
		if err := json.Unmarshal(without, &decoded); err == nil {
			t.Fatal("an Automation without sessionSpendCapUsd decoded, want the Go decoder to require it")
		}
	})
}

// TestShadowLedgerSummaryRoundTrip covers the second of the two DTOs whose
// populated nullable date-time is decoded on the Go side today
// (`liveEgressPromotedAt`, §30.8's own promotion fence). Same defect class
// as TestAutomationRoundTrip above -- see that test's own comment.
//
// PopulatedPromotedAt deliberately pairs the promotion timestamp with a
// real llmSpendUsd: both are nullable, both distinguish "not known" from a
// legitimate zero-or-absent value, and a decode that silently dropped
// either would misreport this surface rather than fail loudly.
func TestShadowLedgerSummaryRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ShadowLedgerSummary")

	t.Run("PopulatedPromotedAt", func(t *testing.T) {
		promotedAt := time.Date(2026, 8, 12, 14, 3, 0, 0, time.UTC)
		spend := 12.34
		roundTrip(t, sch, restdtos.ShadowLedgerSummary{
			RepoFullName:          "narvidev/narvi",
			LiveEgressEnabled:     true,
			LiveEgressPromotedAt:  &promotedAt,
			PendingShadowEraCount: 0,
			Categories:            []restdtos.ShadowLedgerCategory{},
			TotalCount:            0,
			LlmSpendComputed:      true,
			LlmSpendUsd:           restdtos.ShadowLedgerSummaryLlmSpendUsd(&spend),
			Entries:               []restdtos.ShadowLedgerEntry{},
		})
	})

	t.Run("NullPromotedAt", func(t *testing.T) {
		// Never promoted, and no priced turn recorded yet: llmSpendComputed
		// false with a null llmSpendUsd is the "not computed" sentinel, not
		// a real $0.00.
		roundTrip(t, sch, restdtos.ShadowLedgerSummary{
			RepoFullName:          "narvidev/narvi",
			LiveEgressEnabled:     false,
			LiveEgressPromotedAt:  nil,
			PendingShadowEraCount: 3,
			Categories:            []restdtos.ShadowLedgerCategory{},
			TotalCount:            0,
			LlmSpendComputed:      false,
			LlmSpendUsd:           nil,
			Entries:               []restdtos.ShadowLedgerEntry{},
		})
	})
}

// TestSessionActivityRoundTrip covers escalation (technical plan §43.20):
// the session's open workflow escalation, reported whatever awaiting names
// first, so an escalation open beside a plan awaiting approval still
// reaches a client; and null when none is open.
func TestSessionActivityRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/SessionActivity")
	observedAt := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	planSince := time.Date(2026, 10, 1, 8, 59, 0, 0, time.UTC)
	escalatedAt := time.Date(2026, 10, 1, 8, 58, 0, 0, time.UTC)
	const runID = "3f2a1c9e-8d4b-4e6f-9a1b-2c3d4e5f6a7b"
	const planID = "7a6b5c4d-3e2f-4a1b-8c9d-0e1f2a3b4c5d"

	tests := []struct {
		name       string
		awaiting   *restdtos.SessionActivityAwaiting
		escalation *restdtos.SessionActivityEscalation
	}{
		{
			name:       "an escalation open beside a plan awaiting approval",
			awaiting:   &restdtos.SessionActivityAwaiting{Kind: restdtos.SessionActivityAwaitingKindPlan, Id: planID, Since: planSince},
			escalation: &restdtos.SessionActivityEscalation{Id: runID, Since: escalatedAt},
		},
		{
			name:       "an escalation that is the only gate",
			awaiting:   &restdtos.SessionActivityAwaiting{Kind: restdtos.SessionActivityAwaitingKindWorkflowEscalation, Id: runID, Since: escalatedAt},
			escalation: &restdtos.SessionActivityEscalation{Id: runID, Since: escalatedAt},
		},
		{name: "no escalation open", awaiting: nil, escalation: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			roundTrip(t, sch, restdtos.SessionActivity{
				SessionId:             testSessionID,
				Activity:              restdtos.SessionActivityActivityAwaitingApproval,
				Settled:               true,
				PendingTurns:          0,
				InFlightTurn:          nil,
				Awaiting:              tc.awaiting,
				Escalation:            tc.escalation,
				LastRun:               nil,
				SandboxStatus:         &restdtos.SessionActivitySandboxStatus{Value: "ready"},
				Archived:              false,
				SuggestedDelaySeconds: 60,
				ObservedAt:            observedAt,
			})
		})
	}
}

// TestAutomationRuntimeRoundTrip (technical plan §45.3, contracts 1.41.0):
// an automation's runtime, the runtime a create may name and the runtime
// route's body, a run's failure reason -- each launch check refusal, and
// none -- and the runtimes a caller may name, each through the schema and
// back.
func TestAutomationRuntimeRoundTrip(t *testing.T) {
	createdAt := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	t.Run("Automation", func(t *testing.T) {
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/Automation"), restdtos.Automation{
			Id: testSessionID, Name: "nightly audit", Repos: []restdtos.AutomationReposElem{{Name: "widgets", Url: "https://github.com/acme/widgets"}},
			Status: restdtos.AutomationStatusActive, CreatedAt: createdAt, UpdatedAt: createdAt,
			TriggerType: restdtos.AutomationTriggerTypeManual, TriggerConfig: json.RawMessage(`{}`), EnvVars: []restdtos.AutomationEnvVarElem{},
			Runtime: "pi",
		})
	})
	t.Run("CreateAutomationRequest", func(t *testing.T) {
		runtime := "pi"
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateAutomationRequest"), restdtos.CreateAutomationRequest{
			Name: "nightly audit", Repos: []restdtos.AutomationReposElem{{Name: "widgets", Url: "https://github.com/acme/widgets"}},
			TriggerType: restdtos.CreateAutomationRequestTriggerTypeManual, Runtime: &runtime,
		})
	})
	t.Run("UpdateAutomationRuntimeRequest", func(t *testing.T) {
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/UpdateAutomationRuntimeRequest"), restdtos.UpdateAutomationRuntimeRequest{Runtime: "opencode"})
	})
	t.Run("AgentRuntimesResponse", func(t *testing.T) {
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/AgentRuntimesResponse"), restdtos.AgentRuntimesResponse{DefaultRuntime: "opencode", Runtimes: []string{"opencode", "pi"}})
	})
	runSchema := compileSchema(t, restDTOsSchemaPath, "#/$defs/AutomationRun")
	run := func(reason *restdtos.AutomationRunFailureReason) restdtos.AutomationRun {
		return restdtos.AutomationRun{
			Id: testSessionID, InvocationId: testSessionID, AutomationId: testSessionID,
			Target: restdtos.AutomationReposElem{Name: "widgets", Url: "https://github.com/acme/widgets"},
			Status: restdtos.AutomationRunStatusFailed, StartedAt: createdAt, FailureReason: reason,
		}
	}
	for _, reason := range []string{"runtime_unknown", "runtime_unconfigured", "runtime_capability", "runtime_model"} {
		t.Run("AutomationRun/"+reason, func(t *testing.T) {
			roundTrip(t, runSchema, run(&restdtos.AutomationRunFailureReason{Value: reason}))
		})
	}
	t.Run("AutomationRun/none", func(t *testing.T) {
		roundTrip(t, runSchema, run(nil))
	})
}

// TestSessionTurnsRoundTrip (technical plan §45.3, contracts 1.43.0): a
// turn dispatched on pi, a turn never dispatched (every dispatch column
// null), the list carrying both and its truncation flag, and the cost of a
// runtime and of the unrecorded bucket, each through the schema and back;
// and the runtime patterns TurnFacts gives these properties refuse a name
// no runtime has.
func TestSessionTurnsRoundTrip(t *testing.T) {
	createdAt := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	dispatchedAt := createdAt.Add(time.Second)
	name, version, model, effort, messageID := "pi", "1.8.0", "anthropic/claude-haiku-4-5", "high", "0f8d6f3e-2a52-4c1e-9d0f-3b8a1c2d4e5f"
	dispatched := restdtos.SessionTurn{
		Id: testSessionID, Status: restdtos.SessionTurnStatusCompleted, CreatedAt: createdAt, DispatchedAt: &dispatchedAt,
		DispatchedMessageId: &messageID, ModelId: &model, Effort: &effort, PlanMode: true, RuntimeName: &name, RuntimeVersion: &version,
	}
	neverDispatched := restdtos.SessionTurn{Id: testSandboxID, Status: restdtos.SessionTurnStatusFailed, CreatedAt: createdAt}
	turnSchema := compileSchema(t, restDTOsSchemaPath, "#/$defs/SessionTurn")
	t.Run("dispatched", func(t *testing.T) { roundTrip(t, turnSchema, dispatched) })
	t.Run("never_dispatched", func(t *testing.T) { roundTrip(t, turnSchema, neverDispatched) })
	t.Run("ListSessionTurnsResponse", func(t *testing.T) {
		sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/ListSessionTurnsResponse")
		roundTrip(t, sch, restdtos.ListSessionTurnsResponse{Turns: []restdtos.SessionTurn{neverDispatched, dispatched}, Truncated: true})
		roundTrip(t, sch, restdtos.ListSessionTurnsResponse{Turns: []restdtos.SessionTurn{}})
	})
	costSchema := compileSchema(t, restDTOsSchemaPath, "#/$defs/PlatformAnalyticsRuntimeCost")
	t.Run("runtime_cost", func(t *testing.T) {
		roundTrip(t, costSchema, restdtos.PlatformAnalyticsRuntimeCost{RuntimeName: &name, TotalUsd: 4.5})
		roundTrip(t, costSchema, restdtos.PlatformAnalyticsRuntimeCost{TotalUsd: 2})
	})
	for _, tc := range []struct {
		name   string
		schema string
		body   string
	}{
		{"turn runtime name", "SessionTurn", `{"id":"` + testSessionID + `","status":"completed","createdAt":"2026-12-14T09:00:00Z","dispatchedAt":null,"dispatchedMessageId":null,"modelId":null,"effort":null,"planMode":false,"runtimeName":"Pi Agent","runtimeVersion":null}`},
		{"turn runtime version", "SessionTurn", `{"id":"` + testSessionID + `","status":"completed","createdAt":"2026-12-14T09:00:00Z","dispatchedAt":null,"dispatchedMessageId":null,"modelId":null,"effort":null,"planMode":false,"runtimeName":"pi","runtimeVersion":"1.8 beta"}`},
		{"cost runtime name", "PlatformAnalyticsRuntimeCost", `{"runtimeName":"","totalUsd":1}`},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			if err := validateJSON(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/"+tc.schema), []byte(tc.body)); err == nil {
				t.Fatalf("%s accepted %s", tc.schema, tc.body)
			}
		})
	}
}

// TestAddedModelRoundTrip (technical plan §45.3, contracts 1.45.0): a
// model added in Settings awaiting a second administrator, one confirmed
// and retired, the list carrying both, and every write's request body,
// each through the schema and back; one of a provider opened to pi, its id
// naming a maker's model (contracts 1.73.0); and the schema refuses an id
// starting with a slash or holding a space, a provider outside the table, a
// revision of 0 and an effort outside pi's levels.
func TestAddedModelRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	name, reason, lo, hi, confirmer := "Claude Next", "awaiting_confirmation", 0.01, 100.0, testSandboxID
	prices := restdtos.AddedModelPrices{Input: 2500, Output: 10, CacheRead: 0.25, CacheWrite: 0}
	awaiting := restdtos.AddedModel{
		Id: testSessionID, Runtime: "pi", Provider: "anthropic", ModelId: "claude-next-1", Name: &name,
		DeclaredEfforts: []restdtos.AddedModelDeclaredEffortsElem{"low", "medium", "xhigh"}, DefaultEffort: "medium",
		ContextWindow: 200000, Prices: prices, ProbeRepoUrl: "https://github.com/acme/widgets", Revision: 1,
		Status: "inactive", InactiveReason: &reason,
		PricesOutsideBand: []restdtos.AddedModelPriceOutsideBand{{Kind: "input", Price: 2500, BandMin: &lo, BandMax: &hi}},
		PricesSetByUserId: testSessionID, CreatedByUserId: testSessionID, CreatedAt: at, UpdatedAt: at,
	}
	retiredReason := "retired"
	retired := awaiting
	retired.Id, retired.ModelId, retired.Name, retired.Provider, retired.Revision = testSandboxID, "gpt-next", nil, "openai", 4
	retired.InactiveReason, retired.PriceConfirmedByUserId, retired.RetiredAt = &retiredReason, &confirmer, &at
	retired.PricesOutsideBand = []restdtos.AddedModelPriceOutsideBand{{Kind: "cacheWrite", Price: 1}}

	// The probe (contracts 1.46.0): a passed one with its kept and removed
	// efforts, and a queued one with nothing yet.
	pin, piName, sessionID, failedReason := "1.8.0", "pi", testSessionID, "no_tool_call"
	passed := awaiting
	passed.Status, passed.InactiveReason = "active", nil
	passed.LastProbe = &restdtos.AddedModelProbe{
		Status: "passed", Trigger: "runtime_changed", Revision: 1, RuntimeName: &piName, RuntimeVersion: &pin,
		KeptEfforts: []string{"low", "medium"}, RemovedEfforts: restdtos.AddedModelProbeRemovedEfforts{"xhigh": "refused"},
		SessionId: &sessionID, QueuedAt: at, FinishedAt: &at,
	}
	failed := awaiting
	failed.LastProbe = &restdtos.AddedModelProbe{Status: "failed", Trigger: "added", Revision: 1, Reason: &failedReason, SessionId: &sessionID, QueuedAt: at, FinishedAt: &at}
	queued := awaiting
	queued.LastProbe = &restdtos.AddedModelProbe{Status: "queued", Trigger: "requested", Revision: 1, QueuedAt: at}

	modelSchema := compileSchema(t, restDTOsSchemaPath, "#/$defs/AddedModel")
	t.Run("awaiting", func(t *testing.T) { roundTrip(t, modelSchema, awaiting) })
	t.Run("retired", func(t *testing.T) { roundTrip(t, modelSchema, retired) })
	opened := awaiting
	opened.Provider, opened.ModelId = "vercel-ai-gateway", "maker/Next-Large:beta"
	t.Run("an opened provider", func(t *testing.T) { roundTrip(t, modelSchema, opened) })
	t.Run("passed probe", func(t *testing.T) { roundTrip(t, modelSchema, passed) })
	t.Run("failed probe", func(t *testing.T) { roundTrip(t, modelSchema, failed) })
	t.Run("queued probe", func(t *testing.T) { roundTrip(t, modelSchema, queued) })
	t.Run("AddedModelList", func(t *testing.T) {
		sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/AddedModelList")
		roundTrip(t, sch, restdtos.AddedModelList{Models: []restdtos.AddedModel{awaiting, retired}})
		roundTrip(t, sch, restdtos.AddedModelList{Models: []restdtos.AddedModel{}})
	})
	t.Run("CreateAddedModelRequest", func(t *testing.T) {
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/CreateAddedModelRequest"), restdtos.CreateAddedModelRequest{
			Provider: "anthropic", ModelId: "claude-next-1", Name: &name, DeclaredEfforts: []string{"low", "medium"}, DefaultEffort: "medium",
			ContextWindow: 200000, Prices: prices, ProbeRepoUrl: "https://github.com/acme/widgets",
		})
	})
	t.Run("UpdateAddedModelRequest", func(t *testing.T) {
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/UpdateAddedModelRequest"), restdtos.UpdateAddedModelRequest{
			Revision: 3, DeclaredEfforts: []string{"high"}, DefaultEffort: "high", ContextWindow: 1024, Prices: prices, ProbeRepoUrl: "https://github.com/acme/widgets",
		})
	})
	t.Run("ConfirmAddedModelPricesRequest", func(t *testing.T) {
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/ConfirmAddedModelPricesRequest"), restdtos.ConfirmAddedModelPricesRequest{Revision: 2})
	})
	t.Run("SetAddedModelDefaultRequest", func(t *testing.T) {
		roundTrip(t, compileSchema(t, restDTOsSchemaPath, "#/$defs/SetAddedModelDefaultRequest"), restdtos.SetAddedModelDefaultRequest{Revision: 2, DefaultEffort: "low"})
	})

	good, err := json.Marshal(awaiting)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, tc := range []struct{ name, from, to string }{
		{"an id starting with a slash", `"modelId":"claude-next-1"`, `"modelId":"/claude-next-1"`},
		{"an id holding a space", `"modelId":"claude-next-1"`, `"modelId":"claude next-1"`},
		{"a provider outside the table", `"provider":"anthropic"`, `"provider":"otherlab"`},
		{"a revision of 0", `"revision":1`, `"revision":0`},
		{"an effort outside pi's levels", `"medium","xhigh"`, `"medium","extreme"`},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			bad := strings.Replace(string(good), tc.from, tc.to, 1)
			if bad == string(good) {
				t.Fatalf("%q not found in %s", tc.from, good)
			}
			if err := validateJSON(t, modelSchema, []byte(bad)); err == nil {
				t.Fatalf("AddedModel accepted %s", bad)
			}
		})
	}
}
