//go:build integration

package decisioninbox_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/authz"
	domaindecisioninbox "github.com/narvidev/narvi/internal/domain/decisioninbox"
	"github.com/narvidev/narvi/internal/platform"
)

// TestInbox_HeldAutomationIsNeedsAttentionForItsCreatorAndAdmins pins the
// decision inbox's row for an automation whose launches are held because
// its model is not active (technical plan §45.3): one needs_attention row
// per open hold, naming the automation, the model and why, aged from the
// spell's opening -- shown to the automation's creator, whatever their
// role, and to administrators, never to anyone else; a resolved hold shows
// nothing.
func TestInbox_HeldAutomationIsNeedsAttentionForItsCreatorAndAdmins(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	users := narvipg.NewUserStore(pool)
	newUser := func(email string, role sqlcgen.UserRole) sqlcgen.User {
		t.Helper()
		u, err := users.Create(ctx, sqlcgen.CreateUserParams{PrimaryEmail: email, DisplayName: email, Role: role})
		if err != nil {
			t.Fatalf("create %s: %v", email, err)
		}
		return u
	}
	creator := newUser("held-creator@example.com", sqlcgen.UserRoleViewer)
	other := newUser("held-other@example.com", sqlcgen.UserRoleMember)
	bystander := newUser("held-bystander@example.com", sqlcgen.UserRoleMaintainer)
	admin := newUser("held-admin@example.com", sqlcgen.UserRoleAdmin)

	automations := narvipg.NewAutomationStore(pool)
	opened := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	held := func(name string, createdBy pgtype.UUID, reason string, resolved bool) sqlcgen.Automation {
		t.Helper()
		a, err := automations.Create(ctx, sqlcgen.CreateAutomationParams{
			Name: name, Repos: []byte("[]"), CreatedBy: createdBy,
			TriggerType: sqlcgen.AutomationTriggerTypeManual, TriggerConfig: []byte("{}"), EnvVars: []byte("[]"),
		})
		if err != nil {
			t.Fatalf("create automation %s: %v", name, err)
		}
		var resolvedAt *time.Time
		if resolved {
			at := opened.Add(time.Hour)
			resolvedAt = &at
		}
		if _, err := pool.Exec(ctx, `INSERT INTO automation_model_holds (automation_id, model_id, reason, pin, opened_at, resolved_at) VALUES ($1, 'anthropic/claude-next-1', $2, 'test-pin', $3, $4)`,
			a.ID, reason, opened, resolvedAt); err != nil {
			t.Fatalf("hold automation %s: %v", name, err)
		}
		return a
	}
	mine := held("Nightly triage", creator.ID, "probe_failed", false)
	theirs := held("Weekly digest", other.ID, "runtime_changed", false)
	held("Released one", creator.ID, "probe_pending", true)

	deps := decisioninbox.Deps{
		GitHubOutbound:     testBotOutbound,
		Plans:              narvipg.NewPlanStore(pool),
		Sessions:           narvipg.NewSessionStore(pool),
		Participants:       narvipg.NewParticipantStore(pool),
		Automations:        automations,
		Outbox:             narvipg.NewOutboxStore(pool, false),
		ReviewFindings:     narvipg.NewReviewFindingStore(pool),
		SentinelFixes:      narvipg.NewSentinelFixStore(pool),
		Artifacts:          narvipg.NewArtifactStore(pool),
		Identities:         narvipg.NewIdentityStore(pool),
		SCMCache:           decisioninbox.NewSCMCache(&fakeDecisionInboxSourceControl{}, platform.DefaultTimeouts()),
		TokenEncryptionKey: []byte("01234567890123456789012345678901"),
		Timeouts:           platform.DefaultTimeouts(),
		ReviewVerdict:      appreviewverdict.Deps{ReviewVerdicts: narvipg.NewReviewVerdictStore(pool), RepoSettings: narvipg.NewRepoSettingsStore(pool), ReviewFindings: narvipg.NewReviewFindingStore(pool), AutoApprovalOutcomes: narvipg.NewAutoApprovalOutcomeStore(pool), Timeouts: platform.DefaultTimeouts()},
	}
	now := time.Now()

	heldRows := func(actor sqlcgen.User, role authz.Role) map[string]decisioninbox.Item {
		t.Helper()
		result, err := decisioninbox.Build(ctx, deps, actor.ID, role, now)
		if err != nil {
			t.Fatalf("Build (%s): %v", role, err)
		}
		out := map[string]decisioninbox.Item{}
		for _, it := range result.Items {
			if it.HeldModelID == "" {
				continue
			}
			if _, dup := out[it.AutomationID]; dup {
				t.Fatalf("Build (%s): automation %s held twice", role, it.AutomationID)
			}
			out[it.AutomationID] = it
		}
		return out
	}

	for _, tc := range []struct {
		name  string
		actor sqlcgen.User
		role  authz.Role
		want  []sqlcgen.Automation
	}{
		{name: "the creator, a viewer", actor: creator, role: authz.RoleViewer, want: []sqlcgen.Automation{mine}},
		{name: "another creator", actor: other, role: authz.RoleMember, want: []sqlcgen.Automation{theirs}},
		{name: "a maintainer who created neither", actor: bystander, role: authz.RoleMaintainer},
		{name: "an administrator", actor: admin, role: authz.RoleAdmin, want: []sqlcgen.Automation{mine, theirs}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := heldRows(tc.actor, tc.role)
			if len(got) != len(tc.want) {
				t.Fatalf("held rows %+v, want %d", got, len(tc.want))
			}
			for _, a := range tc.want {
				it, ok := got[a.ID.String()]
				if !ok {
					t.Fatalf("held rows %+v lack %s", got, a.Name)
				}
				wantReason := "probe_failed"
				if a.ID == theirs.ID {
					wantReason = "runtime_changed"
				}
				if it.Kind != domaindecisioninbox.KindNeedsAttention || it.Title != a.Name || it.HeldModelID != "anthropic/claude-next-1" || it.HeldReason != wantReason {
					t.Fatalf("row %+v, want needs_attention titled %q holding anthropic/claude-next-1 for %s", it, a.Name, wantReason)
				}
				if !it.EnteredQueueAt.Equal(opened) || it.AgeSeconds < int64((2*time.Hour).Seconds())-5 {
					t.Fatalf("row entered the queue at %v aged %ds, want the spell's opening %v", it.EnteredQueueAt, it.AgeSeconds, opened)
				}
			}
		})
	}
}
