package platform_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
	"github.com/narvidev/narvi/internal/platform"
)

// TestDefaultTimeouts_Valid proves the real shipped defaults actually
// satisfy every invariant chain -- not just that Validate works on
// contrived inputs.
func TestDefaultTimeouts_Valid(t *testing.T) {
	t.Parallel()

	if err := platform.DefaultTimeouts().Validate(); err != nil {
		t.Fatalf("DefaultTimeouts().Validate() = %v, want nil", err)
	}
}

// TestValidate_CatchesEachBrokenLink is table-driven over every pairwise
// relationship Validate checks (§5.4's "provider cap > supervisor >
// bridge > SSE" chain contributes 3 adjacent links; the independent
// "providerHTTPClientTimeout > cold start" and "first_connect_budget >
// image pull + boot p99" pairs contribute one link each -- 5 links total
// from the 8-field design in the original PR-02; §5.3's own reconciler
// orphan-GC debounce fix adds a 6th, independent link:
// "ReconcilerInterval > ReconcilerOrphanConfirmationPeriod", needed for
// app/reconciler.Reconciler's own "confirmed on the SECOND consecutive
// tick" guarantee to actually hold under the shipped defaults -- see that
// field's own doc comment; the H6 audit fix (outbox claim-lease race) adds
// a 7th, independent link: "OutboxClaimDuration > OutboxDeliveryTimeout",
// needed for outboxworker.Builder's own per-row claim-renewal heartbeat to
// actually protect a single delivery attempt -- see OutboxClaimDuration's
// own doc comment). Each case starts from DefaultTimeouts (known-valid)
// and mutates exactly one field so exactly one link breaks, then asserts
// Validate reports a *TimeoutInvariantError naming that exact chain -- so
// the test actually catches someone breaking one specific link later, not
// merely "some error happened".
func TestValidate_CatchesEachBrokenLink(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string
	}{
		{
			name: "ProviderHardCap not > SupervisorTurnCap",
			mutate: func(to *platform.Timeouts) {
				to.SupervisorTurnCap = to.ProviderHardCap
			},
			wantChain: "ProviderHardCap > SupervisorTurnCap",
		},
		{
			name: "SupervisorTurnCap not > TurnDeadline",
			mutate: func(to *platform.Timeouts) {
				to.TurnDeadline = to.SupervisorTurnCap
			},
			wantChain: "SupervisorTurnCap > TurnDeadline",
		},
		{
			name: "TurnDeadline not > SSEInactivityTimeout",
			mutate: func(to *platform.Timeouts) {
				to.SSEInactivityTimeout = to.TurnDeadline
			},
			wantChain: "TurnDeadline > SSEInactivityTimeout",
		},
		{
			name: "ProviderHTTPClientTimeout not > ProviderWorstColdStart",
			mutate: func(to *platform.Timeouts) {
				to.ProviderWorstColdStart = to.ProviderHTTPClientTimeout
			},
			wantChain: "ProviderHTTPClientTimeout > ProviderWorstColdStart",
		},
		{
			name: "FirstConnectBudget not > ImagePullBootP99",
			mutate: func(to *platform.Timeouts) {
				to.ImagePullBootP99 = to.FirstConnectBudget
			},
			wantChain: "FirstConnectBudget > ImagePullBootP99",
		},
		{
			name: "ReconcilerInterval not > ReconcilerOrphanConfirmationPeriod",
			mutate: func(to *platform.Timeouts) {
				to.ReconcilerOrphanConfirmationPeriod = to.ReconcilerInterval
			},
			wantChain: "ReconcilerInterval > ReconcilerOrphanConfirmationPeriod",
		},
		{
			name: "OutboxClaimDuration not > OutboxDeliveryTimeout",
			mutate: func(to *platform.Timeouts) {
				to.OutboxClaimDuration = to.OutboxDeliveryTimeout
			},
			wantChain: "OutboxClaimDuration > OutboxDeliveryTimeout",
		},
		{
			// §8.4 fix ("cron trigger pump has no catch-up for
			// missed evaluations") adds an 8th, independent link:
			// "AutomationCronCatchUpWindow > AutomationEnginePumpInterval",
			// needed for the catch-up window to reliably span at least one
			// missed trigger-pump tick -- see AutomationCronCatchUpWindow's
			// own doc comment.
			name: "AutomationCronCatchUpWindow not > AutomationEnginePumpInterval",
			mutate: func(to *platform.Timeouts) {
				to.AutomationCronCatchUpWindow = to.AutomationEnginePumpInterval
			},
			wantChain: "AutomationCronCatchUpWindow > AutomationEnginePumpInterval",
		},
		{
			// §8.6 ("uploads, blob storage & the in-sandbox
			// download_file tool", §28.4): UploadPendingSweepAfter must
			// stay at least MinTimeoutMargin above
			// UploadAbandonmentSweepInterval, or a pending row could cross
			// the abandonment threshold and still sit unswept for much
			// longer than that threshold's own name implies.
			name: "UploadPendingSweepAfter not > UploadAbandonmentSweepInterval",
			mutate: func(to *platform.Timeouts) {
				to.UploadPendingSweepAfter = to.UploadAbandonmentSweepInterval
			},
			wantChain: "UploadPendingSweepAfter > UploadAbandonmentSweepInterval",
		},
		{
			// §52.4: a stored request outlives at least one sweep.
			name: "RequestStoreRetention not > RequestStoreSweepInterval",
			mutate: func(to *platform.Timeouts) {
				to.RequestStoreRetention = to.RequestStoreSweepInterval
			},
			wantChain: "RequestStoreRetention > RequestStoreSweepInterval",
		},
		{
			// §52.4: an event behind one given-up store call is still
			// answered within its ack window.
			name: "SandboxEventAckTimeout not twice RequestStoreCallTimeout",
			mutate: func(to *platform.Timeouts) {
				to.RequestStoreCallTimeout = to.SandboxEventAckTimeout/2 + time.Millisecond
			},
			wantChain: "SandboxEventAckTimeout > RequestStoreCallTimeout",
		},
		{
			// U1 audit fix (confirmed HIGH finding: "the total budget is
			// smaller than the retry chain it contains"): shrinking
			// AutomationDispatchTotalBudget down to exactly 3x a single
			// call's own worst case (list + throttle + create, un-margined)
			// must be caught -- that leaves the FIRST matching automation
			// in any delivery with no room at all for its own retry chain
			// once the list call has already spent its share.
			name: "AutomationDispatchTotalBudget not >= list + one matching automation's own full retry chain, with margin",
			mutate: func(to *platform.Timeouts) {
				perCall := platform.RetryWorstCaseSleep(to.AutomationDispatchMaxAttempts, to.AutomationDispatchRetryBaseDelay, to.AutomationDispatchRetryMaxDelay)
				to.AutomationDispatchTotalBudget = 3 * perCall
			},
			wantChain: "AutomationDispatchTotalBudget > list call + one matching automation's own full retry chain (throttle + create), with margin",
		},
		{
			// §3.2's boot-evidence fallback may never fire while an agent
			// that shows no evidence can still be booting.
			name: "BootEvidenceFallback not > PreEvidenceAgentBootCeiling",
			mutate: func(to *platform.Timeouts) {
				to.BootEvidenceFallback = to.PreEvidenceAgentBootCeiling()
			},
			wantChain: "BootEvidenceFallback > PreEvidenceAgentBootCeiling",
		},
		{
			// A boot step's timeout raised without the fallback: the
			// ceiling follows the steps, so the link breaks on its own.
			name: "a hook timeout raised past what BootEvidenceFallback covers",
			mutate: func(to *platform.Timeouts) {
				to.HookTimeout = 20 * time.Minute
			},
			wantChain: "BootEvidenceFallback > PreEvidenceAgentBootCeiling",
		},
		{
			// ... and it must fire within the sandbox's own lifetime.
			name: "ProviderHardCap not > FirstConnectBudget + BootEvidenceFallback",
			mutate: func(to *platform.Timeouts) {
				to.BootEvidenceFallback = to.ProviderHardCap - to.FirstConnectBudget
			},
			wantChain: "ProviderHardCap > FirstConnectBudget + BootEvidenceFallback",
		},
		{
			name: "GitHubListOpenPRsForUserTimeout not > DecisionInboxRequiredChecksTimeout",
			mutate: func(to *platform.Timeouts) {
				to.DecisionInboxRequiredChecksTimeout = to.GitHubListOpenPRsForUserTimeout
			},
			wantChain: "GitHubListOpenPRsForUserTimeout > DecisionInboxRequiredChecksTimeout",
		},
		{
			name: "GitHubListOpenPRsForUserTimeout not > DecisionInboxResolveAppIDTimeout",
			mutate: func(to *platform.Timeouts) {
				to.DecisionInboxResolveAppIDTimeout = to.GitHubListOpenPRsForUserTimeout
			},
			wantChain: "GitHubListOpenPRsForUserTimeout > DecisionInboxResolveAppIDTimeout",
		},
		{
			name: "GitHubAppIDCacheTTL not > AutoMergePumpInterval",
			mutate: func(to *platform.Timeouts) {
				to.GitHubAppIDCacheTTL = to.AutoMergePumpInterval
			},
			wantChain: "GitHubAppIDCacheTTL > AutoMergePumpInterval",
		},
		{
			name: "WSTokenTTL not > ClientSubscribeTimeout",
			mutate: func(to *platform.Timeouts) {
				to.WSTokenTTL = to.ClientSubscribeTimeout
			},
			wantChain: "WSTokenTTL > ClientSubscribeTimeout",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)

			err := to.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want an error for broken link %q", tc.wantChain)
			}

			var invErr *platform.TimeoutInvariantError
			if !errors.As(err, &invErr) {
				t.Fatalf("Validate() = %v, want a *TimeoutInvariantError in the chain", err)
			}
			if invErr.Chain != tc.wantChain {
				t.Fatalf("TimeoutInvariantError.Chain = %q, want %q", invErr.Chain, tc.wantChain)
			}
		})
	}
}

// TestPreEvidenceAgentBootCeiling_Defaults pins the sum
// BootEvidenceFallback must outlast (technical plan §3.2), step by step
// with the shipped values, so a change to the steps it counts is a
// deliberate edit here too: a sync of 3 network steps (90s) and 10 local
// ones (30s), 2 SHA probes (5s), 4 hooks (10min) and the retry backoff
// (2s), and 2 build-cleanup steps (30s) -- each step but the backoff plus
// the 10s stop grace. The sync (700s) outlasts the clone and its
// sparse-checkout (2 x 5min10s).
func TestPreEvidenceAgentBootCeiling_Defaults(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	const grace = 10 * time.Second
	sync := 3*(90*time.Second+grace) + 10*(30*time.Second+grace)
	want := sync + 2*(5*time.Second+grace) + 4*(10*time.Minute+grace) + 2*time.Second + 2*(30*time.Second+grace)
	if want != 54*time.Minute+12*time.Second {
		t.Fatalf("hand-computed ceiling = %s, want 54m12s -- fix this test's arithmetic", want)
	}
	if got := to.PreEvidenceAgentBootCeiling(); got != want {
		t.Errorf("PreEvidenceAgentBootCeiling() = %s, want %s", got, want)
	}
	if got := to.BootEvidenceFallback; got != 60*time.Minute {
		t.Errorf("BootEvidenceFallback = %s, want 60m", got)
	}
}

// TestDefaultTimeouts_StandaloneFields proves the PR-06 standalone
// additions (HMACWindow, ShutdownGracePeriod, HealthCheckTimeout) ship with
// sane, non-zero defaults. These fields have no ordering relationship with
// either invariant chain (§ scope note on the struct), so this only checks
// their own values -- not Validate, which never touches them.
func TestDefaultTimeouts_StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.HMACWindow != 5*time.Minute {
		t.Errorf("HMACWindow = %v, want %v (§5.2, explicit)", to.HMACWindow, 5*time.Minute)
	}
	if to.ShutdownGracePeriod <= 0 {
		t.Errorf("ShutdownGracePeriod = %v, want > 0", to.ShutdownGracePeriod)
	}
	if to.HealthCheckTimeout <= 0 {
		t.Errorf("HealthCheckTimeout = %v, want > 0", to.HealthCheckTimeout)
	}
}

// TestDefaultTimeouts_Step07StandaloneFields proves the §3.2 standalone
// additions (sandbox liveness/circuit-breaker/spawn/inactivity fields) ship
// with the exact values §3.2 specifies (or, where §3.2 gives no figure, the
// chosen default documented alongside the field). These fields have no
// ordering relationship with either invariant chain, so this only checks
// their own values -- not Validate, which never touches them.
func TestDefaultTimeouts_Step07StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"SteadyHeartbeatBudget", to.SteadyHeartbeatBudget, 90 * time.Second},
		{"TerminalGracePeriod", to.TerminalGracePeriod, 60 * time.Second},
		{"CircuitBreakerWindow", to.CircuitBreakerWindow, 5 * time.Minute},
		{"SpawnCooldown", to.SpawnCooldown, 30 * time.Second},
		{"SpawnReadyWait", to.SpawnReadyWait, 60 * time.Second},
		{"SpawnStuckTimeout", to.SpawnStuckTimeout, 120 * time.Second},
		{"InactivityTimeout", to.InactivityTimeout, 10 * time.Minute},
		{"InactivityExtension", to.InactivityExtension, 5 * time.Minute},
		{"InactivityMinCheckInterval", to.InactivityMinCheckInterval, 30 * time.Second},
	}

	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// TestDefaultTimeouts_Step11StandaloneFields proves the §2 standalone
// additions (ActorIdleTTL, TimerPumpInterval, TimerClaimDuration) ship
// with the exact values §2 specifies (or, where §2 gives no figure, the
// chosen default documented alongside the field). These fields have no
// ordering relationship with either invariant chain, so this only checks
// their own values -- not Validate, which never touches them.
func TestDefaultTimeouts_Step11StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"ActorIdleTTL", to.ActorIdleTTL, 30 * time.Minute},
		{"TimerPumpInterval", to.TimerPumpInterval, 5 * time.Second},
		{"TimerClaimDuration", to.TimerClaimDuration, 30 * time.Second},
	}

	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// TestDefaultTimeouts_Step13StandaloneFields proves the §6.4 standalone
// additions (HookTimeout, ProcessStopGracePeriod, SupervisorShutdownTimeout,
// RepoSHADiscoveryTimeout) ship with sane, non-zero defaults. These fields
// have no ordering relationship with either invariant chain, so this only
// checks their own values -- not Validate, which never touches them.
func TestDefaultTimeouts_Step13StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"HookTimeout", to.HookTimeout, 10 * time.Minute},
		{"ProcessStopGracePeriod", to.ProcessStopGracePeriod, 10 * time.Second},
		{"SupervisorShutdownTimeout", to.SupervisorShutdownTimeout, 30 * time.Second},
		{"RepoSHADiscoveryTimeout", to.RepoSHADiscoveryTimeout, 5 * time.Second},
	}

	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// TestDefaultTimeouts_Step14StandaloneFields proves the §14.2 standalone
// additions (ServiceReadinessTimeout, ServiceReadinessPollInterval) ship
// with sane, non-zero defaults. These fields have no ordering relationship
// with either invariant chain, so this only checks their own values -- not
// Validate, which never touches them.
func TestDefaultTimeouts_Step14StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"ServiceReadinessTimeout", to.ServiceReadinessTimeout, 30 * time.Second},
		{"ServiceReadinessPollInterval", to.ServiceReadinessPollInterval, 250 * time.Millisecond},
	}

	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// TestDefaultTimeouts_Step15StandaloneFields proves the §6.4 standalone
// additions (RepoCloneTimeout, CredentialFetchTimeout,
// CredentialExpiryBuffer) ship with sane, non-zero defaults. These fields
// have no ordering relationship with either invariant chain, so this only
// checks their own values -- not Validate, which never touches them.
func TestDefaultTimeouts_Step15StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"RepoCloneTimeout", to.RepoCloneTimeout, 5 * time.Minute},
		{"CredentialFetchTimeout", to.CredentialFetchTimeout, 10 * time.Second},
		{"CredentialExpiryBuffer", to.CredentialExpiryBuffer, 5 * time.Minute},
	}

	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// TestDefaultTimeouts_Step18StandaloneFields proves the §3.2 standalone
// addition (SandboxEventAckTimeout) ships with a sane, non-zero default,
// and that adding it did not accidentally break either pre-existing
// invariant chain (it is a standalone field, wired into neither).
func TestDefaultTimeouts_Step18StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.SandboxEventAckTimeout <= 0 {
		t.Errorf("SandboxEventAckTimeout = %v, want > 0", to.SandboxEventAckTimeout)
	}
	if to.SandboxEventAckTimeout != 5*time.Second {
		t.Errorf("SandboxEventAckTimeout = %v, want %v", to.SandboxEventAckTimeout, 5*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (SandboxEventAckTimeout must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step21StandaloneFields proves the §9.3 ("e2e
// happy path") standalone additions (SandboxCommandSendTimeout,
// ScmCredentialTTL, PRCreateTimeout) ship with sane, non-zero defaults,
// and that adding them did not accidentally break either pre-existing
// invariant chain (all three are standalone fields, wired into neither).
func TestDefaultTimeouts_Step21StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.SandboxCommandSendTimeout <= 0 {
		t.Errorf("SandboxCommandSendTimeout = %v, want > 0", to.SandboxCommandSendTimeout)
	}
	if to.ScmCredentialTTL <= 0 {
		t.Errorf("ScmCredentialTTL = %v, want > 0", to.ScmCredentialTTL)
	}
	if to.PRCreateTimeout <= 0 {
		t.Errorf("PRCreateTimeout = %v, want > 0", to.PRCreateTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (§9.3 fields must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_OpenCodeTurnCompletionStandaloneFields proves the
// audit-remediation (outbound-adapters lens, turn-completion batch)
// standalone additions (OpenCodeSSEReconnectInterval, OpenCodeRequestTimeout)
// ship with sane, non-zero defaults -- and that OpenCodeSSEReconnectInterval
// is genuinely much shorter than SSEInactivityTimeout, the specific
// property Adapter.runEventLoop's own reconnect-vs-fallback race fix
// depends on. These fields have no ordering relationship with either
// invariant chain, so this only checks their own values -- not Validate,
// which never touches them.
func TestDefaultTimeouts_OpenCodeTurnCompletionStandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.OpenCodeSSEReconnectInterval <= 0 {
		t.Errorf("OpenCodeSSEReconnectInterval = %v, want > 0", to.OpenCodeSSEReconnectInterval)
	}
	if to.OpenCodeSSEReconnectInterval != 2*time.Second {
		t.Errorf("OpenCodeSSEReconnectInterval = %v, want %v", to.OpenCodeSSEReconnectInterval, 2*time.Second)
	}
	if to.OpenCodeSSEReconnectInterval >= to.SSEInactivityTimeout {
		t.Errorf("OpenCodeSSEReconnectInterval = %v, want strictly less than SSEInactivityTimeout = %v "+
			"(reconnection must have a real chance to beat the per-turn fallback)",
			to.OpenCodeSSEReconnectInterval, to.SSEInactivityTimeout)
	}

	if to.OpenCodeRequestTimeout <= 0 {
		t.Errorf("OpenCodeRequestTimeout = %v, want > 0", to.OpenCodeRequestTimeout)
	}
	if to.OpenCodeRequestTimeout != 30*time.Second {
		t.Errorf("OpenCodeRequestTimeout = %v, want %v", to.OpenCodeRequestTimeout, 30*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (these fields must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_PiProcessFields: pi's closed spawn (technical plan
// §45.3) ships its bounds at their chosen values, each positive, and
// disturbs no chain.
func TestDefaultTimeouts_PiProcessFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"PiVersionCheckTimeout", to.PiVersionCheckTimeout, 10 * time.Second},
		{"PiReadinessTimeout", to.PiReadinessTimeout, 30 * time.Second},
		{"PiRPCCommandTimeout", to.PiRPCCommandTimeout, 15 * time.Second},
		{"PiStopGrace", to.PiStopGrace, 10 * time.Second},
		{"PiLeftoverSweepTimeout", to.PiLeftoverSweepTimeout, 5 * time.Second},
		{"PiReaperExitTimeout", to.PiReaperExitTimeout, 20 * time.Second},
		{"PiSweepPause", to.PiSweepPause, 10 * time.Millisecond},
		{"PiZombieReapInterval", to.PiZombieReapInterval, time.Second},
		{"PiSubAgentDrainTimeout", to.PiSubAgentDrainTimeout, 30 * time.Second},
	}
	for _, tt := range tests {
		if tt.got != tt.want {
			t.Errorf("%s = %v, want %v", tt.name, tt.got, tt.want)
		}
	}
	if to.PiReadinessTimeout != to.OpenCodeReadinessTimeout {
		t.Errorf("PiReadinessTimeout = %v, want OpenCodeReadinessTimeout's %v", to.PiReadinessTimeout, to.OpenCodeReadinessTimeout)
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestDefaultTimeouts_Step44StandaloneField proves §7.2's ("OpenCode
// adapter: context-overflow compaction retry", §7.2) own addition --
// OpenCodeSummarizeTimeout -- ships with a sensible, non-zero default,
// deliberately more generous than OpenCodeRequestTimeout (the field it
// would otherwise silently inherit via doJSON's own per-request wrap, see
// this field's own doc comment), and does not disturb either invariant
// chain.
func TestDefaultTimeouts_Step44StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.OpenCodeSummarizeTimeout <= 0 {
		t.Errorf("OpenCodeSummarizeTimeout = %v, want > 0", to.OpenCodeSummarizeTimeout)
	}
	if to.OpenCodeSummarizeTimeout != 120*time.Second {
		t.Errorf("OpenCodeSummarizeTimeout = %v, want %v", to.OpenCodeSummarizeTimeout, 120*time.Second)
	}
	if to.OpenCodeSummarizeTimeout <= to.OpenCodeRequestTimeout {
		t.Errorf("OpenCodeSummarizeTimeout = %v, want strictly greater than OpenCodeRequestTimeout = %v "+
			"(a real /summarize call against a large context can plausibly run far longer than an ordinary "+
			"session/catalog/message-list call)",
			to.OpenCodeSummarizeTimeout, to.OpenCodeRequestTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_OpenCodeTransientRetryBackoffStandaloneField proves
// this Step's own ("OpenCode adapter: typed transient-error retry")
// addition -- OpenCodeTransientRetryBackoff -- ships with a sensible,
// non-zero default, is deliberately much shorter than
// OpenCodeSummarizeTimeout (a genuinely different kind of duration -- a
// short, deliberately-chosen pause this adapter itself inserts, not a
// bound on how long an external HTTP call is allowed to take -- see this
// field's own doc comment), and does not disturb either invariant chain.
func TestDefaultTimeouts_OpenCodeTransientRetryBackoffStandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.OpenCodeTransientRetryBackoff <= 0 {
		t.Errorf("OpenCodeTransientRetryBackoff = %v, want > 0", to.OpenCodeTransientRetryBackoff)
	}
	if to.OpenCodeTransientRetryBackoff != 2*time.Second {
		t.Errorf("OpenCodeTransientRetryBackoff = %v, want %v", to.OpenCodeTransientRetryBackoff, 2*time.Second)
	}
	if to.OpenCodeTransientRetryBackoff >= to.OpenCodeSummarizeTimeout {
		t.Errorf("OpenCodeTransientRetryBackoff = %v, want strictly less than OpenCodeSummarizeTimeout = %v "+
			"(a deliberately short retry pause, not a bound on a slow HTTP call)",
			to.OpenCodeTransientRetryBackoff, to.OpenCodeSummarizeTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_ClientSocketAccessFields pins the client socket's
// credential and re-check defaults (technical plan §6.2, amended): a
// ws-token lives 2 minutes, enough to reach its subscribe frame, and a
// socket re-checks its subscriber's read access every 60s. Both must
// leave Validate clean.
func TestDefaultTimeouts_ClientSocketAccessFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"WSTokenTTL", to.WSTokenTTL, 2 * time.Minute},
		{"ClientWSAccessRecheckInterval", to.ClientWSAccessRecheckInterval, 60 * time.Second},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestDefaultTimeouts_InboundHygieneStandaloneFields proves the
// audit-remediation (inbound-hygiene lens, WS/REST hygiene batch)
// standalone additions (ClientWSPingInterval, ClientFetchHistoryMinInterval)
// ship with sane, non-zero defaults matching their own documented values.
// These fields have no ordering relationship with either invariant chain,
// so this only checks their own values -- not Validate, which never
// touches them.
func TestDefaultTimeouts_InboundHygieneStandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ClientWSPingInterval <= 0 {
		t.Errorf("ClientWSPingInterval = %v, want > 0", to.ClientWSPingInterval)
	}
	if to.ClientWSPingInterval != 30*time.Second {
		t.Errorf("ClientWSPingInterval = %v, want %v (matches SandboxWSHeartbeatInterval's own cadence, §6.1)", to.ClientWSPingInterval, 30*time.Second)
	}

	if to.ClientFetchHistoryMinInterval <= 0 {
		t.Errorf("ClientFetchHistoryMinInterval = %v, want > 0", to.ClientFetchHistoryMinInterval)
	}
	if to.ClientFetchHistoryMinInterval != 250*time.Millisecond {
		t.Errorf("ClientFetchHistoryMinInterval = %v, want %v", to.ClientFetchHistoryMinInterval, 250*time.Millisecond)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (these fields must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_ExpiredCredentialCleanupStandaloneField proves the
// audit-remediation (outbound-adapters lens, config/platform-hardening
// batch) standalone addition (ExpiredCredentialCleanupInterval) ships with
// a sane, non-zero default matching its own documented value. This field
// has no ordering relationship with either invariant chain, so this only
// checks its own value -- not Validate, which never touches it.
func TestDefaultTimeouts_ExpiredCredentialCleanupStandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ExpiredCredentialCleanupInterval <= 0 {
		t.Errorf("ExpiredCredentialCleanupInterval = %v, want > 0", to.ExpiredCredentialCleanupInterval)
	}
	if to.ExpiredCredentialCleanupInterval != time.Hour {
		t.Errorf("ExpiredCredentialCleanupInterval = %v, want %v", to.ExpiredCredentialCleanupInterval, time.Hour)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step26StandaloneFields proves the §8.5 ("image
// builds") standalone additions ship with sane, non-zero defaults matching
// their own documented values, and that ImageBuildBackoffBase is strictly
// less than ImageBuildBackoffMax (the property domain/imagebuild.
// EvaluateBackoff's own exponential-growth-then-plateau schedule depends
// on). These fields have no ordering relationship with either invariant
// chain, so this only checks their own values -- not Validate, which never
// touches them.
func TestDefaultTimeouts_Step26StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.RepoSHAResolutionTimeout <= 0 {
		t.Errorf("RepoSHAResolutionTimeout = %v, want > 0", to.RepoSHAResolutionTimeout)
	}
	if to.RepoSHAResolutionTimeout != 10*time.Second {
		t.Errorf("RepoSHAResolutionTimeout = %v, want %v", to.RepoSHAResolutionTimeout, 10*time.Second)
	}

	if to.ImageBuildPumpInterval <= 0 {
		t.Errorf("ImageBuildPumpInterval = %v, want > 0", to.ImageBuildPumpInterval)
	}
	if to.ImageBuildPumpInterval != 60*time.Second {
		t.Errorf("ImageBuildPumpInterval = %v, want %v", to.ImageBuildPumpInterval, 60*time.Second)
	}

	if to.ImageBuildBackoffBase <= 0 {
		t.Errorf("ImageBuildBackoffBase = %v, want > 0", to.ImageBuildBackoffBase)
	}
	if to.ImageBuildBackoffMax <= 0 {
		t.Errorf("ImageBuildBackoffMax = %v, want > 0", to.ImageBuildBackoffMax)
	}
	if to.ImageBuildBackoffBase >= to.ImageBuildBackoffMax {
		t.Errorf("ImageBuildBackoffBase = %v, want strictly less than ImageBuildBackoffMax = %v "+
			"(the schedule must actually grow before plateauing)",
			to.ImageBuildBackoffBase, to.ImageBuildBackoffMax)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (§8.5 fields must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step27StandaloneFields proves the §14.3 ("mocking +
// contract drift") standalone addition ships with a sane, non-zero default
// matching its own documented value. This field has no ordering
// relationship with either invariant chain, so this only checks its own
// value -- not Validate, which never touches it.
func TestDefaultTimeouts_Step27StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ContractsFingerprintResolutionTimeout <= 0 {
		t.Errorf("ContractsFingerprintResolutionTimeout = %v, want > 0", to.ContractsFingerprintResolutionTimeout)
	}
	if to.ContractsFingerprintResolutionTimeout != 10*time.Second {
		t.Errorf("ContractsFingerprintResolutionTimeout = %v, want %v", to.ContractsFingerprintResolutionTimeout, 10*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step31StandaloneField proves §5.1's ("webhook
// toolkit") own addition -- WebhookTimestampFreshnessWindow -- is
// populated with a sensible default and does not disturb either
// invariant chain, matching every other standalone addition's own test
// precedent above.
func TestDefaultTimeouts_Step31StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.WebhookTimestampFreshnessWindow <= 0 {
		t.Errorf("WebhookTimestampFreshnessWindow = %v, want > 0", to.WebhookTimestampFreshnessWindow)
	}
	if to.WebhookTimestampFreshnessWindow != 5*time.Minute {
		t.Errorf("WebhookTimestampFreshnessWindow = %v, want %v", to.WebhookTimestampFreshnessWindow, 5*time.Minute)
	}
	if to.WebhookClaimReleaseTimeout != 5*time.Second {
		t.Errorf("WebhookClaimReleaseTimeout = %v, want %v", to.WebhookClaimReleaseTimeout, 5*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step33StandaloneField proves §8.10's ("Slack
// ingress") own addition -- SlackAckTimeout -- is populated with a
// sensible default and does not disturb either invariant chain, matching
// every other standalone addition's own test precedent above.
func TestDefaultTimeouts_Step33StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.SlackAckTimeout <= 0 {
		t.Errorf("SlackAckTimeout = %v, want > 0", to.SlackAckTimeout)
	}
	if to.SlackAckTimeout != 10*time.Second {
		t.Errorf("SlackAckTimeout = %v, want %v", to.SlackAckTimeout, 10*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step35StandaloneFields proves §5.1's ("outbox
// delivery", §5.1) own additions -- OutboxPumpInterval, OutboxBackoffBase,
// OutboxBackoffMax, OutboxDeliveryTimeout, OutboxClaimDuration -- are
// populated with sensible defaults and that Validate() still returns nil.
// Retroactively added by the H6/M15/M17/L13 audit-fix batch (this family
// previously had zero TestDefaultTimeouts_* coverage of its own, despite
// the established per-Step/per-batch "StandaloneField(s)" pattern every
// other family above already follows) -- named for the Step that
// introduced the fields, per that same precedent (e.g.
// TestDefaultTimeouts_Step31StandaloneField/Step33StandaloneField above),
// not for the later audit-fix batch that finally covers them.
//
// Unlike its four siblings, OutboxClaimDuration is NOT purely standalone
// any more: the H6 audit fix (per-row claim renewal, see that field's own
// doc comment) wired it into a new, independent Validate() invariant
// against OutboxDeliveryTimeout, mirroring §5.3's own
// ReconcilerInterval/ReconcilerOrphanConfirmationPeriod precedent of a
// later fix adding one narrow pairwise check outside either named chain --
// so this test also asserts that specific relationship explicitly (not
// just "Validate() returns nil"), the same way
// TestDefaultTimeouts_Step38StandaloneField below asserts
// SlackInteractivityAckTimeout < SlackAckTimeout explicitly rather than
// only checking Validate().
func TestDefaultTimeouts_Step35StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.OutboxPumpInterval <= 0 {
		t.Errorf("OutboxPumpInterval = %v, want > 0", to.OutboxPumpInterval)
	}
	if to.OutboxPumpInterval != 5*time.Second {
		t.Errorf("OutboxPumpInterval = %v, want %v", to.OutboxPumpInterval, 5*time.Second)
	}

	if to.OutboxBackoffBase <= 0 {
		t.Errorf("OutboxBackoffBase = %v, want > 0", to.OutboxBackoffBase)
	}
	if to.OutboxBackoffBase != 30*time.Second {
		t.Errorf("OutboxBackoffBase = %v, want %v", to.OutboxBackoffBase, 30*time.Second)
	}

	if to.OutboxBackoffMax < to.OutboxBackoffBase {
		t.Errorf("OutboxBackoffMax = %v, want >= OutboxBackoffBase = %v", to.OutboxBackoffMax, to.OutboxBackoffBase)
	}
	if to.OutboxBackoffMax != 5*time.Minute {
		t.Errorf("OutboxBackoffMax = %v, want %v", to.OutboxBackoffMax, 5*time.Minute)
	}

	if to.OutboxDeliveryTimeout <= 0 {
		t.Errorf("OutboxDeliveryTimeout = %v, want > 0", to.OutboxDeliveryTimeout)
	}
	if to.OutboxDeliveryTimeout != 15*time.Second {
		t.Errorf("OutboxDeliveryTimeout = %v, want %v", to.OutboxDeliveryTimeout, 15*time.Second)
	}

	if to.OutboxClaimDuration <= 0 {
		t.Errorf("OutboxClaimDuration = %v, want > 0", to.OutboxClaimDuration)
	}
	if to.OutboxClaimDuration != 45*time.Second {
		t.Errorf("OutboxClaimDuration = %v, want %v", to.OutboxClaimDuration, 45*time.Second)
	}
	// The H6 audit-fix invariant this field's own doc comment describes:
	// a single OutboxDeliveryTimeout-bounded delivery attempt must never
	// be able to outlive the claim-renewal window attempt() just
	// refreshed to protect it, with at least MinTimeoutMargin of headroom.
	if to.OutboxClaimDuration < to.OutboxDeliveryTimeout+platform.MinTimeoutMargin {
		t.Errorf("OutboxClaimDuration = %v, want >= OutboxDeliveryTimeout (%v) + MinTimeoutMargin (%v)",
			to.OutboxClaimDuration, to.OutboxDeliveryTimeout, platform.MinTimeoutMargin)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestDefaultTimeouts_Step38StandaloneField proves §8.1's ("plan mode,
// cross-channel") own addition -- SlackInteractivityAckTimeout -- is
// populated with a sensible default, does not disturb either invariant
// chain, and is genuinely much tighter than SlackAckTimeout -- the specific
// property this field exists to fix (a confirmed adversarial-review
// finding): SlackAckTimeout (§8.10) was sized for the Events API's own
// in-thread ack, a completely different and much less time-pressured
// budget than Slack's real interactivity payload ack window (a hard ~3s),
// so reusing it for the interactivity path silently permitted the handler
// to blow well past that real budget under DB contention or a slow Slack
// response.
func TestDefaultTimeouts_Step38StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.SlackInteractivityAckTimeout <= 0 {
		t.Errorf("SlackInteractivityAckTimeout = %v, want > 0", to.SlackInteractivityAckTimeout)
	}
	if to.SlackInteractivityAckTimeout != 2500*time.Millisecond {
		t.Errorf("SlackInteractivityAckTimeout = %v, want %v", to.SlackInteractivityAckTimeout, 2500*time.Millisecond)
	}
	if to.SlackInteractivityAckTimeout >= to.SlackAckTimeout {
		t.Errorf("SlackInteractivityAckTimeout = %v, want strictly less than SlackAckTimeout = %v "+
			"(the interactivity path's real ~3s Slack budget is much tighter than the Events API in-thread ack's own budget)",
			to.SlackInteractivityAckTimeout, to.SlackAckTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step36StandaloneField proves §8.3's ("intent
// classifier", §8.3/§18) own addition -- IntentClassifierLLMTimeout -- is
// populated with a sensible default and does not disturb either invariant
// chain, matching every other standalone addition's own test precedent
// above. Retroactively added by the observability/consolidation audit-fix
// batch's own L13 finding (classifier slice): this field previously had
// NO TestDefaultTimeouts_* coverage of its own at all, unlike every other
// Step/batch-introduced field in this file.
func TestDefaultTimeouts_Step36StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.IntentClassifierLLMTimeout <= 0 {
		t.Errorf("IntentClassifierLLMTimeout = %v, want > 0", to.IntentClassifierLLMTimeout)
	}
	if to.IntentClassifierLLMTimeout != 10*time.Second {
		t.Errorf("IntentClassifierLLMTimeout = %v, want %v", to.IntentClassifierLLMTimeout, 10*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step39StandaloneFields proves §13.2's ("identities
// + full RBAC", §13.2) own additions -- the identity profile-email fetch
// retry knobs and the identity-link-prompt TTL -- are populated with
// sensible defaults and do not disturb either invariant chain.
func TestDefaultTimeouts_Step39StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.IdentityEmailFetchTimeout <= 0 {
		t.Errorf("IdentityEmailFetchTimeout = %v, want > 0", to.IdentityEmailFetchTimeout)
	}
	if to.IdentityEmailFetchMaxAttempts < 1 {
		t.Errorf("IdentityEmailFetchMaxAttempts = %d, want >= 1", to.IdentityEmailFetchMaxAttempts)
	}
	if to.IdentityEmailFetchRetryBaseDelay <= 0 {
		t.Errorf("IdentityEmailFetchRetryBaseDelay = %v, want > 0", to.IdentityEmailFetchRetryBaseDelay)
	}
	if to.IdentityEmailFetchRetryMaxDelay < to.IdentityEmailFetchRetryBaseDelay {
		t.Errorf("IdentityEmailFetchRetryMaxDelay = %v, want >= IdentityEmailFetchRetryBaseDelay = %v",
			to.IdentityEmailFetchRetryMaxDelay, to.IdentityEmailFetchRetryBaseDelay)
	}
	if to.IdentityLinkPromptTTL <= 0 {
		t.Errorf("IdentityLinkPromptTTL = %v, want > 0", to.IdentityLinkPromptTTL)
	}
	if to.SlackInteractivityIdentityFetchTimeout <= 0 {
		t.Errorf("SlackInteractivityIdentityFetchTimeout = %v, want > 0", to.SlackInteractivityIdentityFetchTimeout)
	}
	if to.SlackInteractivityIdentityFetchTimeout >= to.SlackInteractivityAckTimeout {
		t.Errorf("SlackInteractivityIdentityFetchTimeout = %v, want strictly less than SlackInteractivityAckTimeout = %v "+
			"(must leave real margin for the DecidePlan+chat.update calls sharing the same budget)",
			to.SlackInteractivityIdentityFetchTimeout, to.SlackInteractivityAckTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (these fields must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_IdentityEmailFetchWorstCaseTimingBudget is the L13
// audit fix's own ("identity slice") extension of
// TestDefaultTimeouts_Step39StandaloneFields above: that test only checks
// basic field presence/relative ordering, never the actual worst-case
// timing invariant the L5 audit fix (see IdentityEmailFetchTimeout's own
// doc comment) exists to guarantee.
//
// FetchEmailWithRetry's own retry loop (internal/app/identitylink/
// retry.go) runs SYNCHRONOUSLY, inline, on the Slack Events API webhook
// request path, BEFORE thread<->session mapping, turn creation, or the
// in-thread ack (internal/adapters/inbound/slack's own handler.go
// handleEvent, and that package's own doc.go: "a real, common occurrence
// any time this handler doesn't answer within Slack's own ~3s budget").
// This test proves the REAL worst case -- IdentityEmailFetchMaxAttempts
// attempts, EACH genuinely consuming its own IdentityEmailFetchTimeout,
// PLUS every backoff wait between them, pessimistically every wait at
// IdentityEmailFetchRetryMaxDelay (a looser bound than the smaller value
// platform.Retry's own doubling-from-base sequence would actually reach
// for these defaults) -- leaves MEANINGFUL headroom under that ~3s budget
// for the rest of handleEvent's own synchronous work in the same request.
//
// Deliberately a STANDALONE test, not a new Validate() invariant (this
// batch's own L13 finding asks for exactly this choice to be made
// explicitly): every existing Validate() pairwise check (Chain A, Chain
// B, and the two independent additions -- ReconcilerInterval/
// ReconcilerOrphanConfirmationPeriod's and OutboxClaimDuration/
// OutboxDeliveryTimeout's own) compares two Timeouts fields AGAINST EACH
// OTHER, requiring at least MinTimeoutMargin (30s) of headroom between
// them. This budget is different in kind: it compares a computed worst
// case -- built by multiplying/summing THREE Timeouts fields together,
// not comparing one field directly against another -- against an
// EXTERNAL constant (Slack's own real platform requirement, which is not
// itself a Timeouts field at all). A sub-3s budget can never clear a 30s
// margin requirement, so reusing Validate()'s own "check" helper here
// would either be meaningless against MinTimeoutMargin or require a
// SECOND, differently-scaled margin constant that exists solely for this
// one check -- a standalone test asserting the real arithmetic directly
// against that external constant says exactly what is being protected
// without distorting Validate()'s own existing, uniform contract.
//
// HIGH audit fix (IdentityEmailFetchTimeout's own doc comment): the
// underlying default values changed (300ms/3 attempts -> 800ms/2
// attempts, a realistic per-attempt budget instead of an
// arithmetic-driven one), and with them the headroom bar below. The
// PREVIOUS bar required this retry loop to consume at most HALF of
// Slack's ~3s budget -- itself just an artifact of the 300ms/3-attempts
// values being fixed at the time (1.2s worst case comfortably cleared a
// 1.5s bar). That fraction was never an independent requirement; the
// real requirement is that the REST of handleEvent's own synchronous work
// (thread<->session mapping, turn creation, the in-thread ack -- all fast,
// local Postgres operations plus one already-independently-bounded ack
// POST) has enough absolute time left, not any particular percentage of
// the total. Replaced with an absolute floor: at least 1 full second of
// headroom must remain. At the new defaults (2x800ms + 1x150ms = 1.75s
// worst case) that leaves 1.25s, comfortably clearing this floor.
func TestDefaultTimeouts_IdentityEmailFetchWorstCaseTimingBudget(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	// Slack's own real platform requirement (internal/adapters/inbound/
	// slack's own doc.go): answer the webhook within ~3s or Slack
	// redelivers it. Not a platform.Timeouts field -- an external constant
	// this package's own retry-loop budget must stay comfortably inside.
	const slackWebhookAckBudget = 3 * time.Second

	// Meaningful, absolute headroom for the rest of handleEvent's own
	// synchronous work in the same request -- see this test's own doc
	// comment above for why an absolute floor, not a fraction of the
	// budget, is the right bar now.
	const minHeadroom = 1 * time.Second

	attempts := time.Duration(to.IdentityEmailFetchMaxAttempts) * to.IdentityEmailFetchTimeout
	worstCaseBackoff := time.Duration(to.IdentityEmailFetchMaxAttempts-1) * to.IdentityEmailFetchRetryMaxDelay
	worstCase := attempts + worstCaseBackoff

	if worstCase >= slackWebhookAckBudget {
		t.Fatalf("IdentityEmailFetch worst case = %v (MaxAttempts=%d x Timeout=%v + %d waits x RetryMaxDelay=%v), want < Slack's own ~%v webhook-ack budget",
			worstCase, to.IdentityEmailFetchMaxAttempts, to.IdentityEmailFetchTimeout,
			to.IdentityEmailFetchMaxAttempts-1, to.IdentityEmailFetchRetryMaxDelay, slackWebhookAckBudget)
	}

	if headroom := slackWebhookAckBudget - worstCase; headroom < minHeadroom {
		t.Errorf("IdentityEmailFetch worst case = %v, headroom under Slack's ~%v budget = %v, want >= %v for the rest of the handler's own work",
			worstCase, slackWebhookAckBudget, headroom, minHeadroom)
	}
}

// TestDefaultTimeouts_SandboxSecretAndConfigFetchWorstCaseTimingBudget
// is an adversarial-review MEDIUM fix's timing-budget proof,
// mirroring TestDefaultTimeouts_IdentityEmailFetchWorstCaseTimingBudget's
// own shape exactly (a standalone test, not a new Validate() invariant --
// same reasoning: this compares a computed worst case, built by
// multiplying/summing several Timeouts fields together, against an
// EXTERNAL constant, not one field directly against another).
//
// cmd/sandbox-agent's run() calls fetchSandboxSecrets, THEN
// (sequentially, never concurrently) fetchOpenCodeConfig, both before
// `opencode serve` spawns and before the first hook runs -- so the real
// worst case this codebase's own boot sequence can incur from BOTH
// retried fetches together is their two worst cases SUMMED, not either
// one in isolation. FirstConnectBudget (240s, §3.2 -- the control plane's
// own liveness deadline for a sandbox's first WS connection) is the
// external constant every boot-time activity, including both these
// fetches, shares; this test proves the combined worst case leaves
// meaningful headroom for every OTHER boot-time activity (git clone,
// hooks, opencode serve's own readiness wait) that shares the same
// ceiling. A pi session fetches the agent configuration in place of
// OpenCode's configuration and provider credentials, so the larger of the
// two boots' fetches is summed.
func TestDefaultTimeouts_SandboxSecretAndConfigFetchWorstCaseTimingBudget(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	// Meaningful, absolute headroom for every OTHER boot-time activity
	// sharing FirstConnectBudget's own 240s ceiling (git clone, hooks,
	// opencode serve's own readiness wait) -- an absolute floor, mirroring
	// TestDefaultTimeouts_IdentityEmailFetchWorstCaseTimingBudget's own
	// precedent, chosen generously since 240s is a much larger budget than
	// Slack's ~3s one.
	const minHeadroom = 120 * time.Second

	sandboxSecretWorstCase := time.Duration(to.SandboxSecretFetchMaxAttempts)*to.SandboxSecretFetchTimeout +
		time.Duration(to.SandboxSecretFetchMaxAttempts-1)*to.SandboxSecretFetchRetryMaxDelay
	openCodeConfigWorstCase := time.Duration(to.OpenCodeConfigFetchMaxAttempts)*to.OpenCodeConfigFetchTimeout +
		time.Duration(to.OpenCodeConfigFetchMaxAttempts-1)*to.OpenCodeConfigFetchRetryMaxDelay
	// The provider credentials are fetched, retried the same way, before
	// `opencode serve` spawns, inside the same budget (§52.4). A pi
	// session fetches neither at boot, the agent configuration in their
	// place, so the larger of the two boots' fetches is summed.
	providerCredentialWorstCase := time.Duration(to.ProviderCredentialFetchMaxAttempts)*to.ProviderCredentialFetchTimeout +
		time.Duration(to.ProviderCredentialFetchMaxAttempts-1)*to.ProviderCredentialFetchRetryMaxDelay
	agentConfigWorstCase := time.Duration(to.AgentConfigFetchMaxAttempts)*to.AgentConfigFetchTimeout +
		time.Duration(to.AgentConfigFetchMaxAttempts-1)*to.AgentConfigFetchRetryMaxDelay
	combinedWorstCase := sandboxSecretWorstCase + max(openCodeConfigWorstCase+providerCredentialWorstCase, agentConfigWorstCase)

	if combinedWorstCase >= to.FirstConnectBudget {
		t.Fatalf("boot fetches' combined worst case = %v (sandbox-secret %v + opencode-config %v + provider-credential %v, or agent-config %v in their place), want < FirstConnectBudget (%v)",
			combinedWorstCase, sandboxSecretWorstCase, openCodeConfigWorstCase, providerCredentialWorstCase, agentConfigWorstCase, to.FirstConnectBudget)
	}
	if headroom := to.FirstConnectBudget - combinedWorstCase; headroom < minHeadroom {
		t.Errorf("boot fetches' combined worst case = %v, headroom under FirstConnectBudget (%v) = %v, want >= %v for every other boot-time activity",
			combinedWorstCase, to.FirstConnectBudget, headroom, minHeadroom)
	}
}

// TestDefaultTimeouts_GitHubPRPayloadCorrectnessStandaloneField proves the
// audit-remediation (completeness-vs-plan lens, GitHub PR-payload-
// correctness batch) standalone addition (GitHubGetPRTimeout) ships with a
// sane, non-zero default, and that adding it did not disturb either
// pre-existing invariant chain (it is a standalone field, wired into
// neither).
func TestDefaultTimeouts_GitHubPRPayloadCorrectnessStandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.GitHubGetPRTimeout <= 0 {
		t.Errorf("GitHubGetPRTimeout = %v, want > 0", to.GitHubGetPRTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (GitHubGetPRTimeout must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_GitHubGetOpenPRTimeoutStandaloneField proves the H3
// (fifth adversarial-review round) standalone addition -- GitHubGetOpenPRTimeout,
// split out from GitHubGetPRTimeout's own prior misuse at
// internal/app/decisioninbox.RevalidateForAutoMerge's own GetOpenPR call
// site -- ships with a sane, non-zero default, and that adding it did not
// disturb either pre-existing invariant chain, matching every other
// standalone addition's own test precedent above.
func TestDefaultTimeouts_GitHubGetOpenPRTimeoutStandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.GitHubGetOpenPRTimeout <= 0 {
		t.Errorf("GitHubGetOpenPRTimeout = %v, want > 0", to.GitHubGetOpenPRTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (GitHubGetOpenPRTimeout must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step40StandaloneField proves §19.3's ("warm boot:
// fetch-aware git sync", §19.3) own addition -- GitFetchStepTimeout -- ships
// with a sane, non-zero default matching its own documented value (§19.3's
// own explicit "propose 90s"), and that adding it did not disturb either
// pre-existing invariant chain (it is a standalone field, wired into
// neither), matching every other standalone addition's own test precedent
// above.
func TestDefaultTimeouts_Step40StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.GitFetchStepTimeout <= 0 {
		t.Errorf("GitFetchStepTimeout = %v, want > 0", to.GitFetchStepTimeout)
	}
	if to.GitFetchStepTimeout != 90*time.Second {
		t.Errorf("GitFetchStepTimeout = %v, want %v", to.GitFetchStepTimeout, 90*time.Second)
	}

	// GitFetchStepTimeout is deliberately DISTINCT from, and larger than,
	// GitSyncStepTimeout -- the new network-bound fetch step needs more
	// headroom than every other (local-only) git subprocess this package
	// spawns. This is not an enforced Validate() invariant (no ordering
	// relationship is wired for this standalone field, matching every
	// other standalone addition's own precedent), but is a genuine
	// property of the two chosen values worth pinning directly.
	if to.GitFetchStepTimeout <= to.GitSyncStepTimeout {
		t.Errorf("GitFetchStepTimeout = %v, want > GitSyncStepTimeout = %v (network-bound fetch needs more headroom than a local-only git subprocess)",
			to.GitFetchStepTimeout, to.GitSyncStepTimeout)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (GitFetchStepTimeout must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_WarmBootAccessGateStandaloneFields proves the audit
// fix ("warm-boot image access control", HIGH) standalone additions
// (RepoAccessCheckTimeout, RepoAccessCacheTTL) ship with sane, non-zero
// defaults matching their own documented values. These fields have no
// ordering relationship with either invariant chain, so this only checks
// their own values -- not Validate, which never touches them.
func TestDefaultTimeouts_WarmBootAccessGateStandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.RepoAccessCheckTimeout <= 0 {
		t.Errorf("RepoAccessCheckTimeout = %v, want > 0", to.RepoAccessCheckTimeout)
	}
	if to.RepoAccessCheckTimeout != 10*time.Second {
		t.Errorf("RepoAccessCheckTimeout = %v, want %v", to.RepoAccessCheckTimeout, 10*time.Second)
	}

	if to.RepoAccessCacheTTL <= 0 {
		t.Errorf("RepoAccessCacheTTL = %v, want > 0", to.RepoAccessCacheTTL)
	}
	if to.RepoAccessCacheTTL != 10*time.Minute {
		t.Errorf("RepoAccessCacheTTL = %v, want %v", to.RepoAccessCacheTTL, 10*time.Minute)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (these fields must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step42StandaloneField proves §19.2's ("warm boot:
// refresh pump + hook policy", §19.2) own addition -- ImageRefreshCheckInterval
// -- ships with a sane, non-zero default matching its own documented value
// (§19.2's own explicit "propose 10 min"), and that adding it did not
// disturb either pre-existing invariant chain. This field shipped with the
// original diff but -- unlike GitFetchStepTimeout/
// OpenCodeSummarizeTimeout above -- had no standalone-field test of its own
// (an audit finding this batch closes): a NewBuilder/runRefreshPump caller
// constructing a partial Timeouts (several tests already do) would panic
// on time.NewTicker(non-positive duration) with nothing catching it.
func TestDefaultTimeouts_Step42StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ImageRefreshCheckInterval <= 0 {
		t.Errorf("ImageRefreshCheckInterval = %v, want > 0 (runRefreshPump's own time.NewTicker panics on a non-positive duration)", to.ImageRefreshCheckInterval)
	}
	if to.ImageRefreshCheckInterval != 10*time.Minute {
		t.Errorf("ImageRefreshCheckInterval = %v, want %v", to.ImageRefreshCheckInterval, 10*time.Minute)
	}

	// Deliberately much coarser than ImageBuildPumpInterval's own 60s --
	// see the field's own doc comment for why (a staleness-only, not
	// availability, concern).
	if to.ImageRefreshCheckInterval <= to.ImageBuildPumpInterval {
		t.Errorf("ImageRefreshCheckInterval = %v, want > ImageBuildPumpInterval = %v (refresh cadence is deliberately coarser than the build pump's own)",
			to.ImageRefreshCheckInterval, to.ImageBuildPumpInterval)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (ImageRefreshCheckInterval must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_RepoAccessCheckBreakerWindowStandaloneField proves the
// audit-remediation (correctness-availability, finding #5) standalone
// addition -- RepoAccessCheckBreakerWindow -- ships with a sane, non-zero
// default, strictly shorter than RepoAccessCacheTTL (this field damps
// repeated NETWORK CALLS during a transient SCM outage; it must never be
// mistaken for -- or accidentally sized like -- the much longer window a
// genuine access VERDICT is cached for), and does not disturb either
// invariant chain.
func TestDefaultTimeouts_RepoAccessCheckBreakerWindowStandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.RepoAccessCheckBreakerWindow <= 0 {
		t.Errorf("RepoAccessCheckBreakerWindow = %v, want > 0", to.RepoAccessCheckBreakerWindow)
	}
	if to.RepoAccessCheckBreakerWindow != 2*time.Minute {
		t.Errorf("RepoAccessCheckBreakerWindow = %v, want %v", to.RepoAccessCheckBreakerWindow, 2*time.Minute)
	}
	if to.RepoAccessCheckBreakerWindow >= to.RepoAccessCacheTTL {
		t.Errorf("RepoAccessCheckBreakerWindow = %v, want strictly less than RepoAccessCacheTTL = %v "+
			"(damping repeated network calls during an outage is a much shorter-lived concern than caching a genuine access verdict)",
			to.RepoAccessCheckBreakerWindow, to.RepoAccessCacheTTL)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_ImageRefreshClaimStaleAfter proves audit-remediation
// batch B2's own new field (closing the imagebuild refresh-pump crash
// window, see internal/app/imagebuild/doc.go) ships with a sane, non-zero
// default, matching its own documented value, and that it is comfortably
// larger than ImageRefreshCheckInterval -- a lease bound shorter than (or
// too close to) the poll interval itself would reclaim a claim that is
// merely between ticks, not genuinely abandoned.
func TestDefaultTimeouts_ImageRefreshClaimStaleAfter(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ImageRefreshClaimStaleAfter <= 0 {
		t.Errorf("ImageRefreshClaimStaleAfter = %v, want > 0 (ClaimImageBuildForRefresh's own staleness comparison must be meaningful)", to.ImageRefreshClaimStaleAfter)
	}
	if to.ImageRefreshClaimStaleAfter != 30*time.Minute {
		t.Errorf("ImageRefreshClaimStaleAfter = %v, want %v", to.ImageRefreshClaimStaleAfter, 30*time.Minute)
	}
	if to.ImageRefreshClaimStaleAfter <= to.ImageRefreshCheckInterval {
		t.Errorf("ImageRefreshClaimStaleAfter = %v, want > ImageRefreshCheckInterval = %v (must comfortably outlast a normal inter-tick gap, or a claim would be reclaimed while still genuinely in flight)",
			to.ImageRefreshClaimStaleAfter, to.ImageRefreshCheckInterval)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (ImageRefreshClaimStaleAfter must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step58StandaloneFields proves §8.6's ("uploads,
// blob storage & the in-sandbox download_file tool", §28) own additions --
// UploadPresignPutTTL, UploadPresignGetTTL, UploadPendingSweepAfter,
// UploadAbandonmentSweepInterval, ObjectStoreHTTPClientTimeout -- ship with
// sane, non-zero defaults matching their own documented values, that the
// two upload-presign TTLs are ordered as intended (GET is much
// shorter-lived than PUT), and that adding them did not disturb any
// pre-existing invariant chain.
func TestDefaultTimeouts_Step58StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.UploadPresignPutTTL <= 0 {
		t.Errorf("UploadPresignPutTTL = %v, want > 0", to.UploadPresignPutTTL)
	}
	if to.UploadPresignPutTTL != 15*time.Minute {
		t.Errorf("UploadPresignPutTTL = %v, want %v", to.UploadPresignPutTTL, 15*time.Minute)
	}

	if to.UploadPresignGetTTL <= 0 {
		t.Errorf("UploadPresignGetTTL = %v, want > 0", to.UploadPresignGetTTL)
	}
	if to.UploadPresignGetTTL != 5*time.Minute {
		t.Errorf("UploadPresignGetTTL = %v, want %v", to.UploadPresignGetTTL, 5*time.Minute)
	}
	if to.UploadPresignGetTTL >= to.UploadPresignPutTTL {
		t.Errorf("UploadPresignGetTTL = %v, want strictly less than UploadPresignPutTTL = %v "+
			"(a GET redirect is followed within one curl invocation; a PUT may sit open on a slow link)",
			to.UploadPresignGetTTL, to.UploadPresignPutTTL)
	}

	if to.UploadPendingSweepAfter <= 0 {
		t.Errorf("UploadPendingSweepAfter = %v, want > 0", to.UploadPendingSweepAfter)
	}
	if to.UploadPendingSweepAfter != 24*time.Hour {
		t.Errorf("UploadPendingSweepAfter = %v, want %v", to.UploadPendingSweepAfter, 24*time.Hour)
	}

	if to.UploadAbandonmentSweepInterval <= 0 {
		t.Errorf("UploadAbandonmentSweepInterval = %v, want > 0 (a ticker on a non-positive duration panics)", to.UploadAbandonmentSweepInterval)
	}
	if to.UploadAbandonmentSweepInterval != 15*time.Minute {
		t.Errorf("UploadAbandonmentSweepInterval = %v, want %v", to.UploadAbandonmentSweepInterval, 15*time.Minute)
	}

	if to.ObjectStoreHTTPClientTimeout <= 0 {
		t.Errorf("ObjectStoreHTTPClientTimeout = %v, want > 0", to.ObjectStoreHTTPClientTimeout)
	}
	if to.ObjectStoreHTTPClientTimeout != 10*time.Second {
		t.Errorf("ObjectStoreHTTPClientTimeout = %v, want %v", to.ObjectStoreHTTPClientTimeout, 10*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (§8.6's additions must not disturb any invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step59StandaloneFields proves the ChatGPT-account-
// OAuth (§29.5/§29.9) timeout additions carry their own §29-specified
// values and don't disturb any existing invariant chain.
func TestDefaultTimeouts_Step59StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ChatGPTOAuthRefreshMargin <= 0 {
		t.Errorf("ChatGPTOAuthRefreshMargin = %v, want > 0", to.ChatGPTOAuthRefreshMargin)
	}
	if to.ChatGPTOAuthRefreshMargin != 72*time.Hour {
		t.Errorf("ChatGPTOAuthRefreshMargin = %v, want %v (§29.5, explicit)", to.ChatGPTOAuthRefreshMargin, 72*time.Hour)
	}

	if to.ChatGPTOAuthRefreshPumpInterval <= 0 {
		t.Errorf("ChatGPTOAuthRefreshPumpInterval = %v, want > 0 (a ticker on a non-positive duration panics)", to.ChatGPTOAuthRefreshPumpInterval)
	}
	if to.ChatGPTOAuthRefreshPumpInterval != 6*time.Hour {
		t.Errorf("ChatGPTOAuthRefreshPumpInterval = %v, want %v (§29.5, explicit)", to.ChatGPTOAuthRefreshPumpInterval, 6*time.Hour)
	}
	if to.ChatGPTOAuthRefreshPumpInterval >= to.ChatGPTOAuthRefreshMargin {
		t.Errorf("ChatGPTOAuthRefreshPumpInterval = %v, want strictly less than ChatGPTOAuthRefreshMargin = %v "+
			"(the pump must tick comfortably more often than the margin it claims against, or a row could "+
			"expire before the pump ever gets to it)",
			to.ChatGPTOAuthRefreshPumpInterval, to.ChatGPTOAuthRefreshMargin)
	}

	if to.ChatGPTLinkAttemptTTL <= 0 {
		t.Errorf("ChatGPTLinkAttemptTTL = %v, want > 0", to.ChatGPTLinkAttemptTTL)
	}
	if to.ChatGPTLinkAttemptTTL != 15*time.Minute {
		t.Errorf("ChatGPTLinkAttemptTTL = %v, want %v", to.ChatGPTLinkAttemptTTL, 15*time.Minute)
	}

	if to.ChatGPTOAuthHTTPClientTimeout <= 0 {
		t.Errorf("ChatGPTOAuthHTTPClientTimeout = %v, want > 0", to.ChatGPTOAuthHTTPClientTimeout)
	}
	if to.ChatGPTOAuthHTTPClientTimeout != 15*time.Second {
		t.Errorf("ChatGPTOAuthHTTPClientTimeout = %v, want %v", to.ChatGPTOAuthHTTPClientTimeout, 15*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (§8.8's additions must not disturb any invariant chain)", err)
	}
}

func TestDefaultTimeouts_Step62StandaloneFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ReviewVerdictAnalyticsWindow <= 0 {
		t.Errorf("ReviewVerdictAnalyticsWindow = %v, want > 0", to.ReviewVerdictAnalyticsWindow)
	}
	if to.ReviewVerdictAnalyticsWindow != 30*24*time.Hour {
		t.Errorf("ReviewVerdictAnalyticsWindow = %v, want %v (mirrors DecisionInboxLatencyWindow)", to.ReviewVerdictAnalyticsWindow, 30*24*time.Hour)
	}

	if to.AutoMergePumpInterval <= 0 {
		t.Errorf("AutoMergePumpInterval = %v, want > 0 (a ticker on a non-positive duration panics)", to.AutoMergePumpInterval)
	}
	if to.AutoMergePumpInterval != 60*time.Second {
		t.Errorf("AutoMergePumpInterval = %v, want %v", to.AutoMergePumpInterval, 60*time.Second)
	}

	if to.AutoMergeCandidateLookback <= 0 {
		t.Errorf("AutoMergeCandidateLookback = %v, want > 0", to.AutoMergeCandidateLookback)
	}
	if to.AutoMergeCandidateLookback != 7*24*time.Hour {
		t.Errorf("AutoMergeCandidateLookback = %v, want %v", to.AutoMergeCandidateLookback, 7*24*time.Hour)
	}

	if to.DigestPumpInterval <= 0 {
		t.Errorf("DigestPumpInterval = %v, want > 0 (a ticker on a non-positive duration panics)", to.DigestPumpInterval)
	}
	if to.DigestPumpInterval != 5*time.Minute {
		t.Errorf("DigestPumpInterval = %v, want %v", to.DigestPumpInterval, 5*time.Minute)
	}

	if to.DigestChannelDiscoveryLookback <= 0 {
		t.Errorf("DigestChannelDiscoveryLookback = %v, want > 0", to.DigestChannelDiscoveryLookback)
	}
	if to.DigestChannelDiscoveryLookback != 30*24*time.Hour {
		t.Errorf("DigestChannelDiscoveryLookback = %v, want %v", to.DigestChannelDiscoveryLookback, 30*24*time.Hour)
	}

	if to.DigestContentWindow <= 0 {
		t.Errorf("DigestContentWindow = %v, want > 0", to.DigestContentWindow)
	}
	if to.DigestContentWindow != 24*time.Hour {
		t.Errorf("DigestContentWindow = %v, want %v", to.DigestContentWindow, 24*time.Hour)
	}
	if to.DigestContentWindow >= to.DigestChannelDiscoveryLookback {
		t.Errorf("DigestContentWindow = %v, want strictly less than DigestChannelDiscoveryLookback = %v (the daily rollup window must be narrower than the channel-relevance lookback)",
			to.DigestContentWindow, to.DigestChannelDiscoveryLookback)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (§21's additions must not disturb any invariant chain)", err)
	}
}

func TestDefaultTimeouts_Step70StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.ReviewCostBudgetServerReadHeaderTimeout <= 0 {
		t.Errorf("ReviewCostBudgetServerReadHeaderTimeout = %v, want > 0", to.ReviewCostBudgetServerReadHeaderTimeout)
	}
	if to.ReviewCostBudgetServerReadHeaderTimeout != 5*time.Second {
		t.Errorf("ReviewCostBudgetServerReadHeaderTimeout = %v, want %v", to.ReviewCostBudgetServerReadHeaderTimeout, 5*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (§26.5's addition must not disturb any invariant chain)", err)
	}
}

// TestDefaultTimeouts_RequestStoreFields pins the request store's
// retention, sweep and call bound (technical plan §52.4): 14 days, the
// owner's figure; a sweep every hour, a positive interval a ticker can run
// on; 2 seconds for each call the session actor makes; and, on the agent's
// side, 1 second for a step's segments and 2 for a spool's removal.
func TestDefaultTimeouts_RequestStoreFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"RequestStoreRetention", to.RequestStoreRetention, 14 * 24 * time.Hour},
		{"RequestStoreSweepInterval", to.RequestStoreSweepInterval, time.Hour},
		{"RequestStoreCallTimeout", to.RequestStoreCallTimeout, 2 * time.Second},
		{"RequestSegmentSendBudget", to.RequestSegmentSendBudget, time.Second},
		{"PiSpoolRemovalTimeout", to.PiSpoolRemovalTimeout, 2 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s = %v, want %v", tt.name, tt.got, tt.want)
			}
		})
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestModelRelayCallTimeout pins how long a relayed call may run (technical
// plan §45.5): 15 minutes, positive and MinTimeoutMargin below TurnDeadline.
func TestModelRelayCallTimeout(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().ModelRelayCallTimeout; got != 15*time.Minute {
		t.Errorf("ModelRelayCallTimeout = %v, want 15m", got)
	}
	for _, tc := range []struct {
		name  string
		value func(platform.Timeouts) time.Duration
		want  string
	}{
		{"zero", func(platform.Timeouts) time.Duration { return 0 }, "ModelRelayCallTimeout"},
		{"at the margin", func(to platform.Timeouts) time.Duration { return to.TurnDeadline - platform.MinTimeoutMargin }, ""},
		{"within the margin", func(to platform.Timeouts) time.Duration {
			return to.TurnDeadline - platform.MinTimeoutMargin + time.Second
		}, "TurnDeadline > ModelRelayCallTimeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to := platform.DefaultTimeouts()
			to.ModelRelayCallTimeout = tc.value(to)
			err := to.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

// TestModelRelayTimeouts pins the relay's other waits and the links Validate
// keeps between them (technical plan §45.5).
func TestModelRelayTimeouts(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	for _, tc := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"ModelRelayIdleTimeout", to.ModelRelayIdleTimeout, 5 * time.Minute},
		{"ModelRelayPingInterval", to.ModelRelayPingInterval, 15 * time.Second},
		{"ModelRelayPingTimeout", to.ModelRelayPingTimeout, 15 * time.Second},
		{"ModelRelayKeepAliveInterval", to.ModelRelayKeepAliveInterval, 15 * time.Second},
		{"ModelRelaySettleTimeout", to.ModelRelaySettleTimeout, 5 * time.Second},
		{"ModelRelayDrainGrace", to.ModelRelayDrainGrace, 3 * time.Second},
		{"ModelRelayBodyTimeout", to.ModelRelayBodyTimeout, time.Minute},
		{"ModelRelayWriteTimeout", to.ModelRelayWriteTimeout, 30 * time.Second},
		{"ModelRelayCutWriteTimeout", to.ModelRelayCutWriteTimeout, 500 * time.Millisecond},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*platform.Timeouts)
		want string
	}{
		{"an idle wait of none", func(to *platform.Timeouts) { to.ModelRelayIdleTimeout = 0 }, "ModelRelayIdleTimeout"},
		{"an idle wait as long as the call", func(to *platform.Timeouts) { to.ModelRelayIdleTimeout = to.ModelRelayCallTimeout }, "ModelRelayCallTimeout > ModelRelayIdleTimeout"},
		{"no ping", func(to *platform.Timeouts) { to.ModelRelayPingInterval = 0 }, "ModelRelayPingInterval"},
		{"no time to answer a ping", func(to *platform.Timeouts) { to.ModelRelayPingTimeout = 0 }, "ModelRelayPingTimeout"},
		{"a dead connection found after the idle wait", func(to *platform.Timeouts) { to.ModelRelayPingInterval = to.ModelRelayIdleTimeout }, "ModelRelayIdleTimeout > ModelRelayPingInterval + ModelRelayPingTimeout"},
		{"no pause between two comments", func(to *platform.Timeouts) { to.ModelRelayKeepAliveInterval = 0 }, "ModelRelayKeepAliveInterval"},
		{"a comment after the idle wait", func(to *platform.Timeouts) { to.ModelRelayKeepAliveInterval = to.ModelRelayIdleTimeout }, "ModelRelayIdleTimeout > ModelRelayKeepAliveInterval"},
		{"no time to record", func(to *platform.Timeouts) { to.ModelRelaySettleTimeout = 0 }, "ModelRelaySettleTimeout"},
		{"no time to finish", func(to *platform.Timeouts) { to.ModelRelayDrainGrace = 0 }, "ModelRelayDrainGrace"},
		{"no time for a body", func(to *platform.Timeouts) { to.ModelRelayBodyTimeout = 0 }, "ModelRelayBodyTimeout"},
		{"no time for a write", func(to *platform.Timeouts) { to.ModelRelayWriteTimeout = 0 }, "ModelRelayWriteTimeout"},
		{"no time for the last write", func(to *platform.Timeouts) { to.ModelRelayCutWriteTimeout = 0 }, "ModelRelayCutWriteTimeout"},
		{"an ending as long as the shutdown", func(to *platform.Timeouts) {
			to.ModelRelayDrainGrace = to.ShutdownGracePeriod - to.ModelRelaySettleTimeout - 2*to.ModelRelayCutWriteTimeout
		}, "ShutdownGracePeriod > ModelRelayDrainGrace + ModelRelaySettleTimeout + 2 ModelRelayCutWriteTimeout"},
	} {
		to := platform.DefaultTimeouts()
		tc.edit(&to)
		if err := to.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate() = %v, want it to name %q", tc.name, err, tc.want)
		}
	}
	to.ModelRelayDrainGrace = to.ShutdownGracePeriod - to.ModelRelaySettleTimeout - 2*to.ModelRelayCutWriteTimeout - time.Millisecond
	if err := to.Validate(); err != nil {
		t.Errorf("Validate() = %v just under the shutdown, want nil", err)
	}
}

// TestValidate_ReportsAllViolations proves Validate collects every broken
// link (via errors.Join) rather than stopping at the first one.
func TestValidate_ReportsAllViolations(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	to.SupervisorTurnCap = to.ProviderHardCap   // breaks link 1, and each sandbox lifetime's link to it (§35.2)
	to.ImagePullBootP99 = to.FirstConnectBudget // breaks link 5 (independent chain)

	err := to.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want error")
	}

	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("Validate() error %v does not support errors.Join unwrapping", err)
	}

	gotChains := map[string]bool{}
	for _, e := range joined.Unwrap() {
		var invErr *platform.TimeoutInvariantError
		if errors.As(e, &invErr) {
			gotChains[invErr.Chain] = true
		}
	}

	wantChains := []string{
		"ProviderHardCap > SupervisorTurnCap",
		"SandboxLifetimeFor(default) > SupervisorTurnCap",
		"SandboxLifetimeFor(review) > SupervisorTurnCap",
		"FirstConnectBudget > ImagePullBootP99",
	}
	for _, want := range wantChains {
		if !gotChains[want] {
			t.Errorf("Validate() did not report violated chain %q; got chains: %v", want, gotChains)
		}
	}
	if len(gotChains) != len(wantChains) {
		t.Errorf("Validate() reported %d distinct violated chains, want exactly %d (got: %v)", len(gotChains), len(wantChains), gotChains)
	}
}

// TestDefaultTimeouts_Step75StandaloneField proves this Step's own
// ("config/data seeding", §10-P6/§13.4) addition -- SeedRunTimeout --
// ships with a sensible, non-zero default and does not disturb either
// invariant chain (it is a standalone field, wired into neither).
func TestDefaultTimeouts_Step75StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.SeedRunTimeout <= 0 {
		t.Errorf("SeedRunTimeout = %v, want > 0", to.SeedRunTimeout)
	}
	if to.SeedRunTimeout != 5*time.Minute {
		t.Errorf("SeedRunTimeout = %v, want %v", to.SeedRunTimeout, 5*time.Minute)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step120StandaloneField proves this Step's own
// ("analytics: platform-wide rollup", §12.2 item 6) addition --
// PlatformAnalyticsWindow -- ships with a sensible, non-zero default (the
// same 30-day figure ReviewVerdictAnalyticsWindow already uses) and does
// not disturb either invariant chain (it is a standalone field, wired
// into neither).
func TestDefaultTimeouts_Step120StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.PlatformAnalyticsWindow <= 0 {
		t.Errorf("PlatformAnalyticsWindow = %v, want > 0", to.PlatformAnalyticsWindow)
	}
	if to.PlatformAnalyticsWindow != 30*24*time.Hour {
		t.Errorf("PlatformAnalyticsWindow = %v, want %v", to.PlatformAnalyticsWindow, 30*24*time.Hour)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_Step173StandaloneField proves §21.1's amendment's own finding
// F1 addition -- GitHubResolveBaseBranchSHATimeout -- ships with a
// sensible, non-zero default and does not disturb either invariant chain
// (it is a standalone field, wired into neither). Also covers D2's own
// addition (second adversarial-review round) -- DecisionInboxResolveBranchSHATimeout,
// a DISTINCT field for a distinct call site/package (decisioninbox's own
// SCMCache) even though it shares GitHubResolveBaseBranchSHATimeout's own
// chosen value, matching this codebase's own "one named timeout per
// distinct network-call type" convention.
func TestDefaultTimeouts_Step173StandaloneField(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()

	if to.GitHubResolveBaseBranchSHATimeout <= 0 {
		t.Errorf("GitHubResolveBaseBranchSHATimeout = %v, want > 0", to.GitHubResolveBaseBranchSHATimeout)
	}
	if to.GitHubResolveBaseBranchSHATimeout != 10*time.Second {
		t.Errorf("GitHubResolveBaseBranchSHATimeout = %v, want %v", to.GitHubResolveBaseBranchSHATimeout, 10*time.Second)
	}

	// The conventions files a review's bundle carries (§26.4), standalone too.
	if to.GitHubConventionsTimeout != 10*time.Second {
		t.Errorf("GitHubConventionsTimeout = %v, want %v", to.GitHubConventionsTimeout, 10*time.Second)
	}

	if to.DecisionInboxResolveBranchSHATimeout <= 0 {
		t.Errorf("DecisionInboxResolveBranchSHATimeout = %v, want > 0", to.DecisionInboxResolveBranchSHATimeout)
	}
	if to.DecisionInboxResolveBranchSHATimeout != 10*time.Second {
		t.Errorf("DecisionInboxResolveBranchSHATimeout = %v, want %v", to.DecisionInboxResolveBranchSHATimeout, 10*time.Second)
	}

	// DecisionInboxIsAncestorTimeout (D3, second adversarial-review round)
	// had NO assertion anywhere in this file until E7, third
	// adversarial-review round: a zero value here would have made
	// revalidateCore's own IsAncestor call fail on every single
	// invocation (context.WithTimeout with a non-positive duration
	// expires immediately) with no test anywhere noticing, silently
	// disabling the whole D3 fast-forward-tolerance mechanism.
	if to.DecisionInboxIsAncestorTimeout <= 0 {
		t.Errorf("DecisionInboxIsAncestorTimeout = %v, want > 0", to.DecisionInboxIsAncestorTimeout)
	}
	if to.DecisionInboxIsAncestorTimeout != 10*time.Second {
		t.Errorf("DecisionInboxIsAncestorTimeout = %v, want %v", to.DecisionInboxIsAncestorTimeout, 10*time.Second)
	}

	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (this field must not disturb either invariant chain)", err)
	}
}

// TestDefaultTimeouts_DecisionInboxResolveAppIDTimeout pins the shipped
// bound on one read of the App behind a commit status (§21.2): one
// lightweight GET, inside the Merge click's revalidation bound.
func TestDefaultTimeouts_DecisionInboxResolveAppIDTimeout(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	if to.DecisionInboxResolveAppIDTimeout != 10*time.Second {
		t.Errorf("DecisionInboxResolveAppIDTimeout = %v, want %v", to.DecisionInboxResolveAppIDTimeout, 10*time.Second)
	}
	if to.DecisionInboxResolveAppIDTimeout >= to.GitHubListOpenPRsForUserTimeout {
		t.Errorf("DecisionInboxResolveAppIDTimeout = %v, want below GitHubListOpenPRsForUserTimeout (%v), which bounds the revalidation it runs inside", to.DecisionInboxResolveAppIDTimeout, to.GitHubListOpenPRsForUserTimeout)
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestDefaultTimeouts_GitHubAppIDCacheTTL pins how long an App slug's id is
// kept (§21.2): ten minutes, the bound on how long a slug that moved to
// another App keeps its old id, and longer than the auto-merge tick.
func TestDefaultTimeouts_GitHubAppIDCacheTTL(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	if to.GitHubAppIDCacheTTL != 10*time.Minute {
		t.Errorf("GitHubAppIDCacheTTL = %v, want %v", to.GitHubAppIDCacheTTL, 10*time.Minute)
	}
	if to.GitHubAppIDCacheTTL <= to.AutoMergePumpInterval {
		t.Errorf("GitHubAppIDCacheTTL = %v, want above AutoMergePumpInterval (%v)", to.GitHubAppIDCacheTTL, to.AutoMergePumpInterval)
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestDefaultTimeouts_DecisionInboxRequiredChecksTimeout pins the shipped
// bound on one read of a base branch's required checks (§21.2): two
// lightweight GETs, and inside the Merge click's revalidation bound.
func TestDefaultTimeouts_DecisionInboxRequiredChecksTimeout(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	if to.DecisionInboxRequiredChecksTimeout != 20*time.Second {
		t.Errorf("DecisionInboxRequiredChecksTimeout = %v, want %v", to.DecisionInboxRequiredChecksTimeout, 20*time.Second)
	}
	if to.DecisionInboxRequiredChecksTimeout >= to.GitHubListOpenPRsForUserTimeout {
		t.Errorf("DecisionInboxRequiredChecksTimeout = %v, want below GitHubListOpenPRsForUserTimeout (%v), which bounds the revalidation it runs inside", to.DecisionInboxRequiredChecksTimeout, to.GitHubListOpenPRsForUserTimeout)
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestValidate_RequiresPositiveFields is U2's own audit fix (confirmed
// HIGH, SECURITY finding: "the anti-abuse throttle fails open on the zero
// value of its window... Validate() accepts a zero
// AutomationDispatchThrottleWindow -- it only checks pairwise ordering
// between fields, never that a field is set at all"). Table-driven over
// every field this audit traced to the shared "a count/elapsed-time-vs-
// window comparison that is vacuously permissive at window == 0" shape
// (see each field's own doc comment, timeouts.go, for the exact mechanism)
// -- mirrors TestValidate_CatchesEachBrokenLink's own "start from
// DefaultTimeouts (known-valid), mutate exactly one field, assert Validate
// reports it BY NAME" discipline, so this test actually catches someone
// re-introducing a silently-unbounded field later, not merely "some error
// happened".
func TestValidate_RequiresPositiveFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantField string
	}{
		{
			name:      "AutomationDispatchThrottleWindow == 0",
			mutate:    func(to *platform.Timeouts) { to.AutomationDispatchThrottleWindow = 0 },
			wantField: "AutomationDispatchThrottleWindow",
		},
		{
			name:      "CircuitBreakerWindow == 0",
			mutate:    func(to *platform.Timeouts) { to.CircuitBreakerWindow = 0 },
			wantField: "CircuitBreakerWindow",
		},
		{
			name:      "RepoAccessCheckBreakerWindow == 0",
			mutate:    func(to *platform.Timeouts) { to.RepoAccessCheckBreakerWindow = 0 },
			wantField: "RepoAccessCheckBreakerWindow",
		},
		{
			name:      "RepoAccessCheckTimeout == 0",
			mutate:    func(to *platform.Timeouts) { to.RepoAccessCheckTimeout = 0 },
			wantField: "RepoAccessCheckTimeout",
		},
		{
			name:      "RepoAccessCacheTTL == 0",
			mutate:    func(to *platform.Timeouts) { to.RepoAccessCacheTTL = 0 },
			wantField: "RepoAccessCacheTTL",
		},
		{
			name:      "SessionCreateRepoAccessDeadline == 0",
			mutate:    func(to *platform.Timeouts) { to.SessionCreateRepoAccessDeadline = 0 },
			wantField: "SessionCreateRepoAccessDeadline",
		},
		{
			name:      "RepoAccessCacheTTL < 0",
			mutate:    func(to *platform.Timeouts) { to.RepoAccessCacheTTL = -time.Second },
			wantField: "RepoAccessCacheTTL",
		},
		{
			name:      "DecisionInboxRequiredChecksTimeout == 0",
			mutate:    func(to *platform.Timeouts) { to.DecisionInboxRequiredChecksTimeout = 0 },
			wantField: "DecisionInboxRequiredChecksTimeout",
		},
		{
			name:      "DecisionInboxResolveAppIDTimeout == 0",
			mutate:    func(to *platform.Timeouts) { to.DecisionInboxResolveAppIDTimeout = 0 },
			wantField: "DecisionInboxResolveAppIDTimeout",
		},
		{
			name:      "GitHubAppIDCacheTTL == 0",
			mutate:    func(to *platform.Timeouts) { to.GitHubAppIDCacheTTL = 0 },
			wantField: "GitHubAppIDCacheTTL",
		},
		{
			name:      "StallReadTimeout == 0",
			mutate:    func(to *platform.Timeouts) { to.StallReadTimeout = 0 },
			wantField: "StallReadTimeout",
		},
		{
			name:      "WebhookClaimReleaseTimeout == 0",
			mutate:    func(to *platform.Timeouts) { to.WebhookClaimReleaseTimeout = 0 },
			wantField: "WebhookClaimReleaseTimeout",
		},
		{
			name:      "ClientWSAccessRecheckInterval == 0",
			mutate:    func(to *platform.Timeouts) { to.ClientWSAccessRecheckInterval = 0 },
			wantField: "ClientWSAccessRecheckInterval",
		},
		{
			// A negative value is exactly as permissive as zero for every
			// one of these comparisons (elapsed time is never negative
			// either) -- pinned so a future "only reject == 0, not < 0"
			// regression is caught too.
			name:      "AutomationDispatchThrottleWindow < 0",
			mutate:    func(to *platform.Timeouts) { to.AutomationDispatchThrottleWindow = -1 },
			wantField: "AutomationDispatchThrottleWindow",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)

			err := to.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want an error for zero/negative field %q", tc.wantField)
			}

			var posErr *platform.TimeoutMustBePositiveError
			if !errors.As(err, &posErr) {
				t.Fatalf("Validate() = %v, want a *TimeoutMustBePositiveError in the chain", err)
			}
			if posErr.Field != tc.wantField {
				t.Fatalf("TimeoutMustBePositiveError.Field = %q, want %q", posErr.Field, tc.wantField)
			}
		})
	}
}

// TestValidate_DefaultAutomationDispatchTotalBudgetCoversOneFullAutomation
// pins the actual retry-chain math DefaultTimeouts derives
// AutomationDispatchTotalBudget from (U1 audit fix): the list call plus
// ONE matching automation's own two calls (throttle, create), each fully
// retried, must fit inside the shipped default with room to spare -- the
// SAME guarantee Validate()'s own new floor enforces for ANY configured
// budget, proven here specifically against what actually ships.
func TestValidate_DefaultAutomationDispatchTotalBudgetCoversOneFullAutomation(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	perCall := platform.RetryWorstCaseSleep(to.AutomationDispatchMaxAttempts, to.AutomationDispatchRetryBaseDelay, to.AutomationDispatchRetryMaxDelay)
	oneAutomationWorstCase := 3 * perCall // list + throttle + create

	if to.AutomationDispatchTotalBudget <= oneAutomationWorstCase {
		t.Fatalf("AutomationDispatchTotalBudget = %v, want > %v (list call + one matching automation's own full retry chain)", to.AutomationDispatchTotalBudget, oneAutomationWorstCase)
	}
}

// TestDefaultTimeouts_MCPOAuthFields pins the MCP authorization server's
// shipped lifetimes and intervals (technical plan §43.14/§43.16) and that
// none of them is zero. A zero TTL fails closed -- it would make the whole
// flow refuse everything rather than silently widen anything -- while a
// zero MCPGrantLastUsedWriteInterval or MCPDiscoveryCacheMaxAge only
// undoes write coalescing or discovery caching; either way a zero here is
// a broken build, not a configuration.
func TestDefaultTimeouts_MCPOAuthFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"MCPAuthorizationRequestTTL", to.MCPAuthorizationRequestTTL, 10 * time.Minute},
		{"MCPAuthorizationCodeTTL", to.MCPAuthorizationCodeTTL, 60 * time.Second},
		{"MCPAccessTokenTTL", to.MCPAccessTokenTTL, time.Hour},
		{"MCPRefreshTokenTTL", to.MCPRefreshTokenTTL, 30 * 24 * time.Hour},
		{"MCPGrantMaxLifetime", to.MCPGrantMaxLifetime, 90 * 24 * time.Hour},
		{"MCPGrantLastUsedWriteInterval", to.MCPGrantLastUsedWriteInterval, 5 * time.Minute},
		{"MCPDiscoveryCacheMaxAge", to.MCPDiscoveryCacheMaxAge, 5 * time.Minute},
	}
	for _, tc := range tests {
		if tc.got <= 0 {
			t.Errorf("%s = %v, want > 0", tc.name, tc.got)
		}
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestValidate_MCPDiscoveryCacheOrderedAgainstNoToken pins a deliberate
// absence: the discovery documents' cache lifetime is not ordered against
// any token lifetime, because a client refreshing its access token never
// re-reads them (MCPDiscoveryCacheMaxAge's own doc comment). A cache
// lifetime longer than an access token is therefore a valid
// configuration.
func TestValidate_MCPDiscoveryCacheOrderedAgainstNoToken(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	to.MCPDiscoveryCacheMaxAge = 2 * to.MCPAccessTokenTTL
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil: no link orders MCPDiscoveryCacheMaxAge", err)
	}
}

// TestValidate_MCPOAuthChain proves the three MCP ordering links (§43.16)
// are actually checked: breaking any one alone is reported by name.
func TestValidate_MCPOAuthChain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string
	}{
		{
			name:      "code outlives the consent window",
			mutate:    func(to *platform.Timeouts) { to.MCPAuthorizationCodeTTL = to.MCPAuthorizationRequestTTL },
			wantChain: "MCPAuthorizationRequestTTL > MCPAuthorizationCodeTTL",
		},
		{
			name:      "access token outlives the refresh token beside it",
			mutate:    func(to *platform.Timeouts) { to.MCPAccessTokenTTL = to.MCPRefreshTokenTTL },
			wantChain: "MCPRefreshTokenTTL > MCPAccessTokenTTL",
		},
		{
			name:      "refresh token outlives the grant",
			mutate:    func(to *platform.Timeouts) { to.MCPRefreshTokenTTL = to.MCPGrantMaxLifetime },
			wantChain: "MCPGrantMaxLifetime > MCPRefreshTokenTTL",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if err == nil {
				t.Fatalf("Validate() = nil, want an error for broken link %q", tc.wantChain)
			}
			var inv *platform.TimeoutInvariantError
			if !errors.As(err, &inv) {
				t.Fatalf("Validate() = %v, want a *TimeoutInvariantError", err)
			}
			if inv.Chain != tc.wantChain {
				t.Fatalf("TimeoutInvariantError.Chain = %q, want %q", inv.Chain, tc.wantChain)
			}
		})
	}
}

// TestDefaultTimeouts_MCPClientRegistrationFields pins the client
// registration defaults (technical plan §43.15) and that each is positive.
func TestDefaultTimeouts_MCPClientRegistrationFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	tests := []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"MCPClientMetadataFetchTimeout", to.MCPClientMetadataFetchTimeout, 5 * time.Second},
		{"MCPClientMetadataCacheTTL", to.MCPClientMetadataCacheTTL, time.Hour},
		{"MCPDynamicClientUnusedTTL", to.MCPDynamicClientUnusedTTL, 24 * time.Hour},
		{"MCPRegisterRateInterval", to.MCPRegisterRateInterval, 12 * time.Minute},
	}
	for _, tc := range tests {
		if tc.got <= 0 || tc.got != tc.want {
			t.Errorf("%s = %v, want %v (> 0)", tc.name, tc.got, tc.want)
		}
	}
	if to.MCPRegisterRateBurst != 5 {
		t.Errorf("MCPRegisterRateBurst = %d, want 5", to.MCPRegisterRateBurst)
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestValidate_MCPClientRegistrationChain proves every client-registration
// link and positivity check (§43.15) is checked: breaking one alone is
// reported by name.
func TestValidate_MCPClientRegistrationChain(t *testing.T) {
	t.Parallel()

	links := []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string
	}{
		{
			name:      "the fetch outlasts the time its result is trusted",
			mutate:    func(to *platform.Timeouts) { to.MCPClientMetadataFetchTimeout = to.MCPClientMetadataCacheTTL },
			wantChain: "MCPClientMetadataCacheTTL > MCPClientMetadataFetchTimeout",
		},
		{
			name:      "a cached metadata-document client is old enough to sweep",
			mutate:    func(to *platform.Timeouts) { to.MCPDynamicClientUnusedTTL = to.MCPClientMetadataCacheTTL },
			wantChain: "MCPDynamicClientUnusedTTL > MCPClientMetadataCacheTTL",
		},
		{
			name: "a registered client is swept inside its consent window",
			mutate: func(to *platform.Timeouts) {
				to.MCPClientMetadataCacheTTL = to.MCPAuthorizationRequestTTL / 4
				to.MCPDynamicClientUnusedTTL = to.MCPAuthorizationRequestTTL
			},
			wantChain: "MCPDynamicClientUnusedTTL > MCPAuthorizationRequestTTL",
		},
	}
	for _, tc := range links {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			var inv *platform.TimeoutInvariantError
			if err := to.Validate(); !errors.As(err, &inv) || inv.Chain != tc.wantChain {
				t.Fatalf("Validate() = %v, want exactly the broken link %q", err, tc.wantChain)
			}
		})
	}

	t.Run("a zero registration interval is no limit at all", func(t *testing.T) {
		t.Parallel()
		to := platform.DefaultTimeouts()
		to.MCPRegisterRateInterval = 0
		var pos *platform.TimeoutMustBePositiveError
		if err := to.Validate(); !errors.As(err, &pos) || pos.Field != "MCPRegisterRateInterval" {
			t.Fatalf("Validate() = %v, want MCPRegisterRateInterval refused as non-positive", err)
		}
	})
	t.Run("a registration burst below one refuses everything", func(t *testing.T) {
		t.Parallel()
		to := platform.DefaultTimeouts()
		to.MCPRegisterRateBurst = 0
		var cnt *platform.CountMustBePositiveError
		if err := to.Validate(); !errors.As(err, &cnt) || cnt.Field != "MCPRegisterRateBurst" {
			t.Fatalf("Validate() = %v, want MCPRegisterRateBurst refused as below one", err)
		}
	})
}

// TestDefaultTimeouts_MCPEndpointBrakeFields pins the token and
// authorization endpoints' brakes and the pending-request cap (technical
// plan §43.14): 2 s and 10, 3 s and 10, 100 -- and the per-grant brakes on
// /mcp and on narvi_create_session (§43.6/§43.8): 1 s and 30, 1 min and 5.
func TestDefaultTimeouts_MCPEndpointBrakeFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	for _, tc := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"MCPTokenEndpointRateInterval", to.MCPTokenEndpointRateInterval, 2 * time.Second},
		{"MCPAuthorizeRateInterval", to.MCPAuthorizeRateInterval, 3 * time.Second},
		{"MCPCallRateInterval", to.MCPCallRateInterval, time.Second},
		{"MCPCreateSessionRateInterval", to.MCPCreateSessionRateInterval, time.Minute},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		got  int
		want int
	}{
		{"MCPTokenEndpointRateBurst", to.MCPTokenEndpointRateBurst, 10},
		{"MCPAuthorizeRateBurst", to.MCPAuthorizeRateBurst, 10},
		{"MCPMaxPendingAuthorizationRequestsPerClient", to.MCPMaxPendingAuthorizationRequestsPerClient, 100},
		{"MCPCallRateBurst", to.MCPCallRateBurst, 30},
		{"MCPCreateSessionRateBurst", to.MCPCreateSessionRateBurst, 5},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestValidate_MCPEndpointBrakes proves each brake and the cap is checked
// on its own and reported by name (technical plan §43.14, and the per-grant
// brakes of §43.6/§43.8): a zero interval is no limit at all, and a burst
// or cap below one refuses everything.
func TestValidate_MCPEndpointBrakes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		field  string
		mutate func(*platform.Timeouts)
	}{
		{"MCPTokenEndpointRateInterval", func(to *platform.Timeouts) { to.MCPTokenEndpointRateInterval = 0 }},
		{"MCPAuthorizeRateInterval", func(to *platform.Timeouts) { to.MCPAuthorizeRateInterval = -time.Second }},
		{"MCPCallRateInterval", func(to *platform.Timeouts) { to.MCPCallRateInterval = 0 }},
		{"MCPCreateSessionRateInterval", func(to *platform.Timeouts) { to.MCPCreateSessionRateInterval = -time.Minute }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			var pos *platform.TimeoutMustBePositiveError
			if err := to.Validate(); !errors.As(err, &pos) || pos.Field != tc.field {
				t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.field)
			}
		})
	}
	for _, tc := range []struct {
		field  string
		mutate func(*platform.Timeouts)
	}{
		{"MCPTokenEndpointRateBurst", func(to *platform.Timeouts) { to.MCPTokenEndpointRateBurst = 0 }},
		{"MCPAuthorizeRateBurst", func(to *platform.Timeouts) { to.MCPAuthorizeRateBurst = 0 }},
		{"MCPMaxPendingAuthorizationRequestsPerClient", func(to *platform.Timeouts) { to.MCPMaxPendingAuthorizationRequestsPerClient = 0 }},
		{"MCPCallRateBurst", func(to *platform.Timeouts) { to.MCPCallRateBurst = 0 }},
		{"MCPCreateSessionRateBurst", func(to *platform.Timeouts) { to.MCPCreateSessionRateBurst = -1 }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			var cnt *platform.CountMustBePositiveError
			if err := to.Validate(); !errors.As(err, &cnt) || cnt.Field != tc.field {
				t.Fatalf("Validate() = %v, want %s refused as below one", err, tc.field)
			}
		})
	}
}

// TestDefaultTimeouts_MCPStatusDelayFields pins the status delay table
// (technical plan §43.20): 15 s starting, 5 s queued, 10 s running, 5 s
// delivering, 60 s awaiting a person, 300 s settled, clamped to [2 s,
// 300 s] -- and the 10-minute bound on a push/PR delivery.
func TestDefaultTimeouts_MCPStatusDelayFields(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	for _, tc := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"MCPStatusDelayStarting", to.MCPStatusDelayStarting, 15 * time.Second},
		{"MCPStatusDelayQueued", to.MCPStatusDelayQueued, 5 * time.Second},
		{"MCPStatusDelayRunning", to.MCPStatusDelayRunning, 10 * time.Second},
		{"MCPStatusDelayDelivering", to.MCPStatusDelayDelivering, 5 * time.Second},
		{"MCPStatusDelayAwaitingHuman", to.MCPStatusDelayAwaitingHuman, 60 * time.Second},
		{"MCPStatusDelaySettled", to.MCPStatusDelaySettled, 300 * time.Second},
		{"MCPStatusDelayFloor", to.MCPStatusDelayFloor, 2 * time.Second},
		{"MCPStatusDelayCeiling", to.MCPStatusDelayCeiling, 300 * time.Second},
		{"MCPStatusDeliveryWindow", to.MCPStatusDeliveryWindow, 10 * time.Minute},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if err := to.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

// TestTimeouts_Validate_MCPStatusDelay proves every status-delay link is
// checked on its own and reported by name (technical plan §43.20): each
// per-activity value below the floor, each above the ceiling, and a
// non-positive floor. A value exactly on a bound is accepted -- the links
// carry no margin.
func TestTimeouts_Validate_MCPStatusDelay(t *testing.T) {
	t.Parallel()

	fields := []struct {
		name string
		ptr  func(*platform.Timeouts) *time.Duration
	}{
		{"MCPStatusDelayStarting", func(to *platform.Timeouts) *time.Duration { return &to.MCPStatusDelayStarting }},
		{"MCPStatusDelayQueued", func(to *platform.Timeouts) *time.Duration { return &to.MCPStatusDelayQueued }},
		{"MCPStatusDelayRunning", func(to *platform.Timeouts) *time.Duration { return &to.MCPStatusDelayRunning }},
		{"MCPStatusDelayDelivering", func(to *platform.Timeouts) *time.Duration { return &to.MCPStatusDelayDelivering }},
		{"MCPStatusDelayScheduled", func(to *platform.Timeouts) *time.Duration { return &to.MCPStatusDelayScheduled }},
		{"MCPStatusDelayAwaitingHuman", func(to *platform.Timeouts) *time.Duration { return &to.MCPStatusDelayAwaitingHuman }},
		{"MCPStatusDelaySettled", func(to *platform.Timeouts) *time.Duration { return &to.MCPStatusDelaySettled }},
	}
	for _, f := range fields {
		t.Run(f.name+" below the floor", func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			*f.ptr(&to) = to.MCPStatusDelayFloor - time.Millisecond
			want := f.name + " >= MCPStatusDelayFloor"
			var inv *platform.TimeoutInvariantError
			if err := to.Validate(); !errors.As(err, &inv) || inv.Chain != want {
				t.Fatalf("Validate() = %v, want exactly the broken link %q", err, want)
			}
		})
		t.Run(f.name+" above the ceiling", func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			*f.ptr(&to) = to.MCPStatusDelayCeiling + time.Millisecond
			want := "MCPStatusDelayCeiling >= " + f.name
			var inv *platform.TimeoutInvariantError
			if err := to.Validate(); !errors.As(err, &inv) || inv.Chain != want {
				t.Fatalf("Validate() = %v, want exactly the broken link %q", err, want)
			}
		})
		t.Run(f.name+" on either bound is accepted", func(t *testing.T) {
			t.Parallel()
			for _, bound := range []string{"floor", "ceiling"} {
				to := platform.DefaultTimeouts()
				if bound == "floor" {
					*f.ptr(&to) = to.MCPStatusDelayFloor
				} else {
					*f.ptr(&to) = to.MCPStatusDelayCeiling
				}
				if err := to.Validate(); err != nil {
					t.Fatalf("%s on the %s: Validate() = %v, want nil", f.name, bound, err)
				}
			}
		})
	}

	t.Run("a zero floor suggests reading again at once", func(t *testing.T) {
		t.Parallel()
		to := platform.DefaultTimeouts()
		to.MCPStatusDelayFloor = 0
		var pos *platform.TimeoutMustBePositiveError
		if err := to.Validate(); !errors.As(err, &pos) || pos.Field != "MCPStatusDelayFloor" {
			t.Fatalf("Validate() = %v, want MCPStatusDelayFloor refused as non-positive", err)
		}
	})
	t.Run("a zero scheduled margin suggests reading before the handler has run", func(t *testing.T) {
		t.Parallel()
		for _, margin := range []time.Duration{0, -time.Second} {
			to := platform.DefaultTimeouts()
			to.MCPStatusScheduledMargin = margin
			var pos *platform.TimeoutMustBePositiveError
			if err := to.Validate(); !errors.As(err, &pos) || pos.Field != "MCPStatusScheduledMargin" {
				t.Fatalf("margin %v: Validate() = %v, want MCPStatusScheduledMargin refused as non-positive", margin, err)
			}
		}
	})
	t.Run("a ceiling below the floor breaks a link", func(t *testing.T) {
		t.Parallel()
		to := platform.DefaultTimeouts()
		to.MCPStatusDelayCeiling = to.MCPStatusDelayFloor - time.Millisecond
		var inv *platform.TimeoutInvariantError
		if err := to.Validate(); !errors.As(err, &inv) {
			t.Fatalf("Validate() = %v, want a broken status-delay link", err)
		}
	})
}

// TestTimeouts_Validate_MCPStatusDeliveryWindow proves the bound on a
// push/PR delivery (technical plan §43.20) stays above one repo's whole
// chain from the turn's completion at its own limits -- the snapshot mint
// the push waits behind, the remote URL read, the push, the head sha read,
// the branch sha resolution and the pull request -- with MinTimeoutMargin:
// a window that would let a slow but still-healthy delivery read finished
// before its pull request appears is refused, by name, and so is any one
// of those limits raised beneath an unchanged window (review round 3's P5:
// the snapshot mint was missing, so a 5-minute mint passed Validate with a
// 10m45s chain against a 10-minute window). Exactly on the margin is
// accepted.
func TestTimeouts_Validate_MCPStatusDeliveryWindow(t *testing.T) {
	t.Parallel()

	const chain = "MCPStatusDeliveryWindow > SnapshotMintTimeout + RepoSHADiscoveryTimeout + RepoCloneTimeout + RepoSHADiscoveryTimeout + RepoSHAResolutionTimeout + PRCreateTimeout"
	inside := func(to platform.Timeouts) time.Duration {
		return to.SnapshotMintTimeout + 2*to.RepoSHADiscoveryTimeout + to.RepoCloneTimeout + to.RepoSHAResolutionTimeout + to.PRCreateTimeout
	}
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		broken bool
	}{
		{"the shipped defaults hold", func(*platform.Timeouts) {}, false},
		{"exactly the margin above is accepted", func(to *platform.Timeouts) { to.MCPStatusDeliveryWindow = inside(*to) + platform.MinTimeoutMargin }, false},
		{"one millisecond short of the margin", func(to *platform.Timeouts) {
			to.MCPStatusDeliveryWindow = inside(*to) + platform.MinTimeoutMargin - time.Millisecond
		}, true},
		{"a window shorter than one push", func(to *platform.Timeouts) { to.MCPStatusDeliveryWindow = time.Minute }, true},
		{"a push limit raised beneath the window", func(to *platform.Timeouts) { to.RepoCloneTimeout = to.MCPStatusDeliveryWindow }, true},
		{"a PR creation limit raised beneath the window", func(to *platform.Timeouts) { to.PRCreateTimeout = to.MCPStatusDeliveryWindow }, true},
		{"the reviewers' case: a 5-minute snapshot mint the push waits behind", func(to *platform.Timeouts) { to.SnapshotMintTimeout = 5 * time.Minute }, true},
		{"a snapshot mint limit raised to exactly fill the margin", func(to *platform.Timeouts) {
			to.SnapshotMintTimeout += to.MCPStatusDeliveryWindow - inside(*to) - platform.MinTimeoutMargin + time.Millisecond
		}, true},
		{"a sha discovery limit raised beneath the window (counted twice: remote URL and pushed head)", func(to *platform.Timeouts) {
			to.RepoSHADiscoveryTimeout += (to.MCPStatusDeliveryWindow-inside(*to)-platform.MinTimeoutMargin)/2 + time.Millisecond
		}, true},
		{"a sha resolution limit raised beneath the window", func(to *platform.Timeouts) {
			to.RepoSHAResolutionTimeout += to.MCPStatusDeliveryWindow - inside(*to) - platform.MinTimeoutMargin + time.Millisecond
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			found := false
			for _, e := range errs {
				var inv *platform.TimeoutInvariantError
				if errors.As(e, &inv) && inv.Chain == chain {
					found = true
				}
			}
			if found != tc.broken {
				t.Fatalf("Validate() = %v; link %q broken = %v, want %v", err, chain, found, tc.broken)
			}
		})
	}
}

// TestTimeouts_Validate_MCPStatusDeliveryWindow_SecondPushStartsInside
// proves the link the push endpoint's window rests on (technical plan
// §30.4): the second repository's push of a delivery -- after the snapshot
// mint, the first repository's remote URL read, push and head sha read,
// and its own remote URL read -- starts inside MCPStatusDeliveryWindow by
// MinTimeoutMargin, so a delivery of two repositories at their slowest is
// accepted for both. A sha discovery limit raised
// past it is refused even where the one-repository chain still holds.
func TestTimeouts_Validate_MCPStatusDeliveryWindow_SecondPushStartsInside(t *testing.T) {
	t.Parallel()

	const chain = "MCPStatusDeliveryWindow > SnapshotMintTimeout + RepoSHADiscoveryTimeout + RepoCloneTimeout + RepoSHADiscoveryTimeout + RepoSHADiscoveryTimeout"
	const oneRepoChain = "MCPStatusDeliveryWindow > SnapshotMintTimeout + RepoSHADiscoveryTimeout + RepoCloneTimeout + RepoSHADiscoveryTimeout + RepoSHAResolutionTimeout + PRCreateTimeout"
	inside := func(to platform.Timeouts) time.Duration {
		return to.SnapshotMintTimeout + 3*to.RepoSHADiscoveryTimeout + to.RepoCloneTimeout
	}
	for _, tc := range []struct {
		name          string
		mutate        func(*platform.Timeouts)
		broken        bool
		oneRepoBroken bool
	}{
		{name: "the shipped defaults hold", mutate: func(*platform.Timeouts) {}},
		{name: "exactly the margin above is accepted", mutate: func(to *platform.Timeouts) {
			to.MCPStatusDeliveryWindow = inside(*to) + platform.MinTimeoutMargin
			to.PRCreateTimeout, to.RepoSHAResolutionTimeout = to.RepoSHADiscoveryTimeout, 0
		}},
		{name: "one millisecond short of the margin", mutate: func(to *platform.Timeouts) {
			to.MCPStatusDeliveryWindow = inside(*to) + platform.MinTimeoutMargin - time.Millisecond
			to.PRCreateTimeout, to.RepoSHAResolutionTimeout = 0, 0
		}, broken: true},
		{name: "a sha discovery limit the one-repository chain still holds", mutate: func(to *platform.Timeouts) {
			to.RepoSHADiscoveryTimeout = 75 * time.Second
		}, broken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			found, oneRepoFound := false, false
			for _, e := range errs {
				var inv *platform.TimeoutInvariantError
				if errors.As(e, &inv) {
					found = found || inv.Chain == chain
					oneRepoFound = oneRepoFound || inv.Chain == oneRepoChain
				}
			}
			if found != tc.broken {
				t.Fatalf("Validate() = %v; link %q broken = %v, want %v", err, chain, found, tc.broken)
			}
			if oneRepoFound != tc.oneRepoBroken {
				t.Fatalf("Validate() = %v; link %q broken = %v, want %v", err, oneRepoChain, oneRepoFound, tc.oneRepoBroken)
			}
		})
	}
}

// TestDefaultTimeouts_MCPWaitFields pins the bounded wait's shipped values
// (technical plan §43.20, row 182's piece (b), owner decisions D2 and D4,
// the latter strengthened by review round 1): a 25-second maximum polled
// every second, two waits per grant (or per user for a cookie), four per
// user across every grant and the browser, and 32 per replica.
func TestDefaultTimeouts_MCPWaitFields(t *testing.T) {
	t.Parallel()
	to := platform.DefaultTimeouts()
	if to.MCPWaitMaxDuration != 25*time.Second || to.MCPWaitPollInterval != time.Second {
		t.Fatalf("MCPWaitMaxDuration %v, MCPWaitPollInterval %v, want 25s and 1s", to.MCPWaitMaxDuration, to.MCPWaitPollInterval)
	}
	if to.MCPWaitMaxConcurrentPerKey != 2 || to.MCPWaitMaxConcurrentPerUser != 4 || to.MCPWaitMaxConcurrentPerReplica != 32 {
		t.Fatalf("MCPWaitMaxConcurrentPerKey %d, MCPWaitMaxConcurrentPerUser %d, MCPWaitMaxConcurrentPerReplica %d, want 2, 4 and 32",
			to.MCPWaitMaxConcurrentPerKey, to.MCPWaitMaxConcurrentPerUser, to.MCPWaitMaxConcurrentPerReplica)
	}
}

// TestTimeouts_Validate_MCPWait proves every link of the bounded wait's
// block (the MCPWait* fields' own doc comment) is enforced on its own and
// reported by name: the interval positive and strictly below the maximum,
// no longer than the status delay floor and strictly below the shutdown
// grace period, every cap at least one, and the caps nested -- per key at
// most per user, per user at most per replica. Each boundary that is still
// valid is accepted.
func TestTimeouts_Validate_MCPWait(t *testing.T) {
	t.Parallel()

	type want struct {
		chain string // a *TimeoutInvariantError or *CountInvariantError with this Chain
		field string // or a positive-value error naming this field
	}
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   *want
	}{
		{"the shipped defaults hold", func(*platform.Timeouts) {}, nil},
		{"an interval just below the maximum is accepted", func(to *platform.Timeouts) {
			to.MCPWaitMaxDuration = 2 * time.Second
			to.MCPWaitPollInterval = 2*time.Second - time.Millisecond
			// A session result's live-read budget stays below the wait
			// bound (TestTimeouts_Validate_SessionResult), so it follows.
			to.SessionResultLiveReadBudget = time.Second
		}, nil},
		{"an interval equal to the maximum", func(to *platform.Timeouts) { to.MCPWaitMaxDuration = to.MCPWaitPollInterval },
			&want{chain: "MCPWaitMaxDuration > MCPWaitPollInterval"}},
		{"a maximum below the interval", func(to *platform.Timeouts) { to.MCPWaitMaxDuration = to.MCPWaitPollInterval / 2 },
			&want{chain: "MCPWaitMaxDuration > MCPWaitPollInterval"}},
		{"an interval equal to the status delay floor is accepted", func(to *platform.Timeouts) { to.MCPWaitPollInterval = to.MCPStatusDelayFloor }, nil},
		{"an interval above the status delay floor", func(to *platform.Timeouts) { to.MCPWaitPollInterval = to.MCPStatusDelayFloor + time.Millisecond },
			&want{chain: "MCPStatusDelayFloor >= MCPWaitPollInterval"}},
		{"an interval equal to the shutdown grace period", func(to *platform.Timeouts) {
			to.ShutdownGracePeriod = to.MCPWaitPollInterval
		}, &want{chain: "ShutdownGracePeriod > MCPWaitPollInterval"}},
		{"a zero interval polls in a hot loop", func(to *platform.Timeouts) { to.MCPWaitPollInterval = 0 }, &want{field: "MCPWaitPollInterval"}},
		{"a negative interval", func(to *platform.Timeouts) { to.MCPWaitPollInterval = -time.Second }, &want{field: "MCPWaitPollInterval"}},
		{"a per-key cap of zero refuses every wait", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerKey = 0 }, &want{field: "MCPWaitMaxConcurrentPerKey"}},
		{"a per-user cap of zero refuses every wait", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerUser = 0 }, &want{field: "MCPWaitMaxConcurrentPerUser"}},
		{"a per-replica cap of zero refuses every wait", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerReplica = 0 }, &want{field: "MCPWaitMaxConcurrentPerReplica"}},
		{"caps of one are accepted", func(to *platform.Timeouts) {
			to.MCPWaitMaxConcurrentPerKey = 1
			to.MCPWaitMaxConcurrentPerUser = 1
			to.MCPWaitMaxConcurrentPerReplica = 1
		}, nil},
		{"a per-key cap equal to the per-user cap is accepted", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerKey = to.MCPWaitMaxConcurrentPerUser }, nil},
		{"a per-key cap above the per-user cap", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerKey = to.MCPWaitMaxConcurrentPerUser + 1 },
			&want{chain: "MCPWaitMaxConcurrentPerUser >= MCPWaitMaxConcurrentPerKey"}},
		{"a per-user cap equal to the per-replica cap is accepted", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerUser = to.MCPWaitMaxConcurrentPerReplica }, nil},
		{"a per-user cap above the per-replica cap", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerUser = to.MCPWaitMaxConcurrentPerReplica + 1 },
			&want{chain: "MCPWaitMaxConcurrentPerReplica >= MCPWaitMaxConcurrentPerUser"}},
		{"a per-user cap below the shipped per-key cap", func(to *platform.Timeouts) { to.MCPWaitMaxConcurrentPerUser = to.MCPWaitMaxConcurrentPerKey - 1 },
			&want{chain: "MCPWaitMaxConcurrentPerUser >= MCPWaitMaxConcurrentPerKey"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			found := false
			for _, e := range errs {
				var inv *platform.TimeoutInvariantError
				var order *platform.CountInvariantError
				var pos *platform.TimeoutMustBePositiveError
				var count *platform.CountMustBePositiveError
				switch {
				case tc.want.chain != "" && errors.As(e, &inv) && inv.Chain == tc.want.chain:
					found = true
				case tc.want.chain != "" && errors.As(e, &order) && order.Chain == tc.want.chain:
					found = true
				case tc.want.field != "" && errors.As(e, &pos) && pos.Field == tc.want.field:
					found = true
				case tc.want.field != "" && errors.As(e, &count) && count.Field == tc.want.field:
					found = true
				}
			}
			if !found {
				t.Fatalf("Validate() = %v, want the broken link %+v reported", err, *tc.want)
			}
		})
	}
}

func TestDefaultTimeouts_SessionResultFields(t *testing.T) {
	t.Parallel()
	to := platform.DefaultTimeouts()
	for _, f := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"SessionResultLiveReadBudget", to.SessionResultLiveReadBudget, 20 * time.Second},
		{"SessionResultDelayUnsettled", to.SessionResultDelayUnsettled, 30 * time.Second},
		{"SessionResultDelayLiveRead", to.SessionResultDelayLiveRead, 60 * time.Second},
		{"SessionResultDelaySettled", to.SessionResultDelaySettled, 300 * time.Second},
		{"SessionResultDelayFloor", to.SessionResultDelayFloor, 30 * time.Second},
		{"SessionResultDelayCeiling", to.SessionResultDelayCeiling, 300 * time.Second},
	} {
		if f.got != f.want {
			t.Errorf("%s = %v, want %v", f.name, f.got, f.want)
		}
	}
}

// TestTimeouts_Validate_SessionResult proves every link of a session
// result's block (the SessionResult* fields' own doc comment) is enforced
// on its own and reported by name: the live-read budget positive and
// strictly below MCPWaitMaxDuration, the delay floor strictly above the
// budget, and every table value inside [floor, ceiling]. Each boundary that
// is still valid is accepted.
func TestTimeouts_Validate_SessionResult(t *testing.T) {
	t.Parallel()

	type want struct {
		chain string // a *TimeoutInvariantError with this Chain
		field string // or a positive-value error naming this field
	}
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   *want
	}{
		{"the shipped defaults hold", func(*platform.Timeouts) {}, nil},
		{"a budget just below the wait bound is accepted", func(to *platform.Timeouts) {
			to.SessionResultLiveReadBudget = to.MCPWaitMaxDuration - time.Millisecond
		}, nil},
		{"a budget equal to the wait bound", func(to *platform.Timeouts) { to.SessionResultLiveReadBudget = to.MCPWaitMaxDuration },
			&want{chain: "MCPWaitMaxDuration > SessionResultLiveReadBudget"}},
		{"a budget above the wait bound", func(to *platform.Timeouts) {
			to.SessionResultLiveReadBudget = to.MCPWaitMaxDuration + time.Second
		}, &want{chain: "MCPWaitMaxDuration > SessionResultLiveReadBudget"}},
		{"a zero budget reads nothing live", func(to *platform.Timeouts) { to.SessionResultLiveReadBudget = 0 }, &want{field: "SessionResultLiveReadBudget"}},
		{"a negative budget", func(to *platform.Timeouts) { to.SessionResultLiveReadBudget = -time.Second }, &want{field: "SessionResultLiveReadBudget"}},
		{"a floor equal to the budget", func(to *platform.Timeouts) { to.SessionResultDelayFloor = to.SessionResultLiveReadBudget },
			&want{chain: "SessionResultDelayFloor > SessionResultLiveReadBudget"}},
		{"a floor just above the budget is accepted", func(to *platform.Timeouts) {
			to.SessionResultDelayFloor = to.SessionResultLiveReadBudget + time.Millisecond
		}, nil},
		{"a value below the floor", func(to *platform.Timeouts) {
			to.SessionResultDelayUnsettled = to.SessionResultDelayFloor - time.Millisecond
		}, &want{chain: "SessionResultDelayUnsettled >= SessionResultDelayFloor"}},
		{"a value equal to the floor is accepted", func(to *platform.Timeouts) { to.SessionResultDelayLiveRead = to.SessionResultDelayFloor }, nil},
		{"a value above the ceiling", func(to *platform.Timeouts) {
			to.SessionResultDelaySettled = to.SessionResultDelayCeiling + time.Millisecond
		}, &want{chain: "SessionResultDelayCeiling >= SessionResultDelaySettled"}},
		{"a ceiling below the live-read value", func(to *platform.Timeouts) {
			to.SessionResultDelayCeiling = to.SessionResultDelayLiveRead - time.Millisecond
		}, &want{chain: "SessionResultDelayCeiling >= SessionResultDelayLiveRead"}},
		{"a value equal to the ceiling is accepted", func(to *platform.Timeouts) { to.SessionResultDelayUnsettled = to.SessionResultDelayCeiling }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			found := false
			for _, e := range errs {
				var inv *platform.TimeoutInvariantError
				var pos *platform.TimeoutMustBePositiveError
				switch {
				case tc.want.chain != "" && errors.As(e, &inv) && inv.Chain == tc.want.chain:
					found = true
				case tc.want.field != "" && errors.As(e, &pos) && pos.Field == tc.want.field:
					found = true
				}
			}
			if !found {
				t.Fatalf("Validate() = %v, want the broken link %+v reported", err, *tc.want)
			}
		})
	}
}

func TestDefaultTimeouts_ActorLockFields(t *testing.T) {
	t.Parallel()
	to := platform.DefaultTimeouts()
	for _, f := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"ActorHydrateTimeout", to.ActorHydrateTimeout, 2 * time.Second},
		{"ActorLockStatementTimeout", to.ActorLockStatementTimeout, time.Second},
		{"ActorLockProbeInterval", to.ActorLockProbeInterval, 10 * time.Second},
		// Half the probe interval: a connect stuck on a silent host ends
		// well before the next tick, instead of pgxpool's 2 minutes.
		{"ActorLockConnectAttemptTimeout", to.ActorLockConnectAttemptTimeout, 5 * time.Second},
		// Half the hydration bound, and ten of Postgres's 100 ms looks for
		// the backend's end.
		{"ActorLockOrphanTerminateWait", to.ActorLockOrphanTerminateWait, time.Second},
		{"ActorLockServerKeepaliveIdle", to.ActorLockServerKeepaliveIdle, 10 * time.Second},
		{"ActorLockServerKeepaliveInterval", to.ActorLockServerKeepaliveInterval, 5 * time.Second},
		// idle + interval × count: what the server keeps an orphaned lock
		// backend for, and the tcp_user_timeout the lock connection asks for.
		{"ActorLockServerReapTime()", to.ActorLockServerReapTime(), 25 * time.Second},
	} {
		if f.got != f.want {
			t.Errorf("%s = %v, want %v", f.name, f.got, f.want)
		}
	}
	if got, want := to.ActorLockServerKeepaliveCount, 3; got != want {
		t.Errorf("ActorLockServerKeepaliveCount = %d, want %d", got, want)
	}
}

// TestTimeouts_Validate_ActorLock proves every link of the session actor's
// lock-connection block (the Actor* fields' own doc comment) is enforced on
// its own: each link broken alone yields exactly one error, its own, named
// by chain; each boundary that still holds is accepted; and a zero or
// negative value is refused by name. The connect-attempt bound lies below
// the probe interval, and is linked to nothing else. The wait for a lost
// connection's backend to end lies below the hydration bound, in whole
// milliseconds -- the server reads it in those, and 0 asks it not to wait.
// The server keepalives' reap time lies strictly
// between one probe plus its statement and the timer claim; each keepalive
// is positive, and the two the server reads in seconds are whole ones --
// a fraction, and above all a value under a second, would reach the server
// as 0, its default of hours.
func TestTimeouts_Validate_ActorLock(t *testing.T) {
	t.Parallel()

	type want struct {
		chain        string // exactly one *TimeoutInvariantError with this Chain
		field        string // or a *TimeoutMustBePositiveError naming this field
		count        string // or a *CountMustBePositiveError naming this field
		wholeSeconds string // or a *TimeoutMustBeWholeSecondsError naming this field
		wholeMillis  string // or a *TimeoutMustBeWholeMillisecondsError naming this field
	}
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   *want
		// exact reports that the broken link must be the ONLY error; a zero
		// hydration bound, for one, also breaks the statement link below it.
		exact bool
	}{
		{"the shipped defaults hold", func(*platform.Timeouts) {}, nil, true},

		{"a statement bound equal to the hydration bound", func(to *platform.Timeouts) {
			to.ActorLockStatementTimeout = to.ActorHydrateTimeout
		}, &want{chain: "ActorHydrateTimeout > ActorLockStatementTimeout"}, true},
		// The orphan wait comes down with the hydration bound, so the
		// statement link is the only one tested.
		{"a statement bound above the hydration bound", func(to *platform.Timeouts) {
			to.ActorHydrateTimeout = 500 * time.Millisecond
			to.ActorLockOrphanTerminateWait = to.ActorHydrateTimeout / 2
		}, &want{chain: "ActorHydrateTimeout > ActorLockStatementTimeout"}, true},
		{"a statement bound just below the hydration bound is accepted", func(to *platform.Timeouts) {
			to.ActorLockStatementTimeout = to.ActorHydrateTimeout - time.Millisecond
		}, nil, true},

		{"a hydration bound equal to the timer claim", func(to *platform.Timeouts) {
			to.ActorHydrateTimeout = to.TimerClaimDuration
		}, &want{chain: "TimerClaimDuration > ActorHydrateTimeout"}, true},
		{"a hydration bound above the timer claim", func(to *platform.Timeouts) {
			to.ActorHydrateTimeout = to.TimerClaimDuration + time.Millisecond
		}, &want{chain: "TimerClaimDuration > ActorHydrateTimeout"}, true},
		// A claim that short breaks the reap-time link below it too.
		{"a timer claim below the hydration bound", func(to *platform.Timeouts) {
			to.TimerClaimDuration = to.ActorHydrateTimeout - time.Millisecond
		}, &want{chain: "TimerClaimDuration > ActorHydrateTimeout"}, false},
		{"a hydration bound just below the timer claim is accepted", func(to *platform.Timeouts) {
			to.ActorHydrateTimeout = to.TimerClaimDuration - time.Millisecond
		}, nil, true},

		// Each of these three also lowers the connect-attempt bound below
		// the probe interval, so the statement link is the only one tested.
		{"a probe interval equal to the statement bound", func(to *platform.Timeouts) {
			to.ActorLockProbeInterval = to.ActorLockStatementTimeout
			to.ActorLockConnectAttemptTimeout = to.ActorLockProbeInterval / 4
		}, &want{chain: "ActorLockProbeInterval > ActorLockStatementTimeout"}, true},
		{"a probe interval below the statement bound", func(to *platform.Timeouts) {
			to.ActorLockProbeInterval = to.ActorLockStatementTimeout / 2
			to.ActorLockConnectAttemptTimeout = to.ActorLockProbeInterval / 4
		}, &want{chain: "ActorLockProbeInterval > ActorLockStatementTimeout"}, true},
		{"a probe interval just above the statement bound is accepted", func(to *platform.Timeouts) {
			to.ActorLockProbeInterval = to.ActorLockStatementTimeout + time.Millisecond
			to.ActorLockConnectAttemptTimeout = to.ActorLockProbeInterval / 4
		}, nil, true},

		{"a zero hydration bound fails every hydration", func(to *platform.Timeouts) { to.ActorHydrateTimeout = 0 },
			&want{field: "ActorHydrateTimeout"}, false},
		{"a negative hydration bound", func(to *platform.Timeouts) { to.ActorHydrateTimeout = -time.Second },
			&want{field: "ActorHydrateTimeout"}, false},
		{"a zero statement bound", func(to *platform.Timeouts) { to.ActorLockStatementTimeout = 0 },
			&want{field: "ActorLockStatementTimeout"}, true},
		{"a negative statement bound", func(to *platform.Timeouts) { to.ActorLockStatementTimeout = -time.Second },
			&want{field: "ActorLockStatementTimeout"}, true},
		{"a zero probe interval probes in a hot loop", func(to *platform.Timeouts) { to.ActorLockProbeInterval = 0 },
			&want{field: "ActorLockProbeInterval"}, false},
		{"a negative probe interval", func(to *platform.Timeouts) { to.ActorLockProbeInterval = -time.Second },
			&want{field: "ActorLockProbeInterval"}, false},
		{"a zero connect-attempt bound waits on a silent host forever", func(to *platform.Timeouts) { to.ActorLockConnectAttemptTimeout = 0 },
			&want{field: "ActorLockConnectAttemptTimeout"}, true},
		{"a negative connect-attempt bound", func(to *platform.Timeouts) { to.ActorLockConnectAttemptTimeout = -time.Second },
			&want{field: "ActorLockConnectAttemptTimeout"}, true},
		// The connect-attempt bound (5 s by default) against the probe
		// interval (10 s by default)...
		{"a connect-attempt bound equal to the probe interval", func(to *platform.Timeouts) {
			to.ActorLockConnectAttemptTimeout = to.ActorLockProbeInterval
		}, &want{chain: "ActorLockProbeInterval > ActorLockConnectAttemptTimeout"}, true},
		{"a connect-attempt bound of pgxpool's 2 minutes, above the probe interval", func(to *platform.Timeouts) {
			to.ActorLockConnectAttemptTimeout = 2 * time.Minute
		}, &want{chain: "ActorLockProbeInterval > ActorLockConnectAttemptTimeout"}, true},
		{"a connect-attempt bound just below the probe interval is accepted", func(to *platform.Timeouts) {
			to.ActorLockConnectAttemptTimeout = to.ActorLockProbeInterval - time.Millisecond
		}, nil, true},
		// ...and against nothing else.
		{"a connect-attempt bound below the hydration bound is accepted: nothing links them", func(to *platform.Timeouts) {
			to.ActorLockConnectAttemptTimeout = to.ActorHydrateTimeout / 2
		}, nil, true},

		// The wait for a lost connection's backend to end (1 s by default)
		// against the hydration bound (2 s by default).
		{"an orphan wait equal to the hydration bound", func(to *platform.Timeouts) {
			to.ActorLockOrphanTerminateWait = to.ActorHydrateTimeout
		}, &want{chain: "ActorHydrateTimeout > ActorLockOrphanTerminateWait"}, true},
		{"an orphan wait above the hydration bound", func(to *platform.Timeouts) {
			to.ActorLockOrphanTerminateWait = to.ActorHydrateTimeout + time.Millisecond
		}, &want{chain: "ActorHydrateTimeout > ActorLockOrphanTerminateWait"}, true},
		{"an orphan wait just below the hydration bound is accepted", func(to *platform.Timeouts) {
			to.ActorLockOrphanTerminateWait = to.ActorHydrateTimeout - time.Millisecond
		}, nil, true},
		{"a zero orphan wait asks the server not to wait", func(to *platform.Timeouts) { to.ActorLockOrphanTerminateWait = 0 },
			&want{field: "ActorLockOrphanTerminateWait"}, true},
		{"a negative orphan wait", func(to *platform.Timeouts) { to.ActorLockOrphanTerminateWait = -time.Second },
			&want{field: "ActorLockOrphanTerminateWait"}, true},
		{"an orphan wait under a millisecond would reach the server as 0", func(to *platform.Timeouts) {
			to.ActorLockOrphanTerminateWait = 500 * time.Microsecond
		}, &want{wholeMillis: "ActorLockOrphanTerminateWait"}, true},
		{"an orphan wait with a fraction of a millisecond", func(to *platform.Timeouts) {
			to.ActorLockOrphanTerminateWait = time.Second + time.Microsecond
		}, &want{wholeMillis: "ActorLockOrphanTerminateWait"}, true},
		{"a one-millisecond orphan wait is accepted", func(to *platform.Timeouts) {
			to.ActorLockOrphanTerminateWait = time.Millisecond
		}, nil, true},

		// The reap time (idle + interval × count, 25 s by default) against
		// one probe and its statement (11 s by default)...
		{"a reap time equal to one probe and its statement", func(to *platform.Timeouts) {
			to.ActorLockServerKeepaliveIdle, to.ActorLockServerKeepaliveInterval, to.ActorLockServerKeepaliveCount = 5*time.Second, 2*time.Second, 3
		}, &want{chain: "ActorLockServerReapTime > ActorLockProbeInterval + ActorLockStatementTimeout"}, true},
		{"a reap time below one probe", func(to *platform.Timeouts) {
			to.ActorLockServerKeepaliveIdle, to.ActorLockServerKeepaliveInterval, to.ActorLockServerKeepaliveCount = time.Second, time.Second, 1
		}, &want{chain: "ActorLockServerReapTime > ActorLockProbeInterval + ActorLockStatementTimeout"}, true},
		{"a reap time just above one probe and its statement is accepted", func(to *platform.Timeouts) {
			to.ActorLockStatementTimeout = time.Second - time.Millisecond
			to.ActorLockServerKeepaliveIdle, to.ActorLockServerKeepaliveInterval, to.ActorLockServerKeepaliveCount = 5*time.Second, 2*time.Second, 3
		}, nil, true},
		// ...and against the timer claim (30 s by default).
		{"a reap time equal to the timer claim", func(to *platform.Timeouts) {
			to.TimerClaimDuration = to.ActorLockServerReapTime()
		}, &want{chain: "TimerClaimDuration > ActorLockServerReapTime"}, true},
		{"a reap time above the timer claim", func(to *platform.Timeouts) {
			to.ActorLockServerKeepaliveCount = 6
		}, &want{chain: "TimerClaimDuration > ActorLockServerReapTime"}, true},
		{"a reap time just below the timer claim is accepted", func(to *platform.Timeouts) {
			to.TimerClaimDuration = to.ActorLockServerReapTime() + time.Millisecond
		}, nil, true},

		{"a zero keepalive idle reaches the server as its default", func(to *platform.Timeouts) { to.ActorLockServerKeepaliveIdle = 0 },
			&want{field: "ActorLockServerKeepaliveIdle"}, true},
		{"a negative keepalive idle", func(to *platform.Timeouts) { to.ActorLockServerKeepaliveIdle = -time.Second },
			&want{field: "ActorLockServerKeepaliveIdle"}, true},
		// A zero or negative interval shrinks the reap time below one probe too.
		{"a zero keepalive interval reaches the server as its default", func(to *platform.Timeouts) { to.ActorLockServerKeepaliveInterval = 0 },
			&want{field: "ActorLockServerKeepaliveInterval"}, false},
		{"a negative keepalive interval", func(to *platform.Timeouts) { to.ActorLockServerKeepaliveInterval = -time.Second },
			&want{field: "ActorLockServerKeepaliveInterval"}, false},
		{"a zero keepalive count reaches the server as its default", func(to *platform.Timeouts) { to.ActorLockServerKeepaliveCount = 0 },
			&want{count: "ActorLockServerKeepaliveCount"}, false},
		{"a keepalive idle under a second would reach the server as 0", func(to *platform.Timeouts) {
			to.ActorLockServerKeepaliveIdle = 500 * time.Millisecond
		}, &want{wholeSeconds: "ActorLockServerKeepaliveIdle"}, true},
		{"a keepalive idle with a fraction of a second", func(to *platform.Timeouts) {
			to.ActorLockServerKeepaliveIdle = 10*time.Second + 500*time.Millisecond
		}, &want{wholeSeconds: "ActorLockServerKeepaliveIdle"}, true},
		{"a keepalive interval with a fraction of a second", func(to *platform.Timeouts) {
			to.ActorLockServerKeepaliveInterval = 5*time.Second + time.Millisecond
		}, &want{wholeSeconds: "ActorLockServerKeepaliveInterval"}, true},
		{"one-second keepalives are accepted", func(to *platform.Timeouts) {
			to.ActorLockServerKeepaliveIdle, to.ActorLockServerKeepaliveInterval, to.ActorLockServerKeepaliveCount = 7*time.Second, time.Second, 5
		}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			found := 0
			for _, e := range errs {
				var inv *platform.TimeoutInvariantError
				var pos *platform.TimeoutMustBePositiveError
				var cnt *platform.CountMustBePositiveError
				var whole *platform.TimeoutMustBeWholeSecondsError
				var wholeMillis *platform.TimeoutMustBeWholeMillisecondsError
				switch {
				case tc.want.chain != "" && errors.As(e, &inv) && inv.Chain == tc.want.chain:
					found++
				case tc.want.field != "" && errors.As(e, &pos) && pos.Field == tc.want.field:
					found++
				case tc.want.count != "" && errors.As(e, &cnt) && cnt.Field == tc.want.count:
					found++
				case tc.want.wholeSeconds != "" && errors.As(e, &whole) && whole.Field == tc.want.wholeSeconds:
					found++
				case tc.want.wholeMillis != "" && errors.As(e, &wholeMillis) && wholeMillis.Field == tc.want.wholeMillis:
					found++
				}
			}
			if found != 1 {
				t.Fatalf("Validate() = %v, want the broken link %+v reported exactly once", err, *tc.want)
			}
			if tc.exact && len(errs) != 1 {
				t.Fatalf("Validate() reported %d errors, want only the broken link %+v: %v", len(errs), *tc.want, err)
			}
		})
	}
}

// TestValidate_SlackInteractivityReplyTimeout pins the split of Slack's
// interactivity ack window for a click on a plan's Approve or Reject button
// (technical plan §8.1, §13.2): the shipped 800ms reply budget, the
// decision's share being the window less it, so the two together fill the
// window and never exceed it; a reply budget refused at zero or below; and
// the identity fetch, the decision's first step, kept strictly inside the
// decision's share, each broken link reported alone.
func TestValidate_SlackInteractivityReplyTimeout(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	if got, want := to.SlackInteractivityReplyTimeout, 800*time.Millisecond; got != want {
		t.Errorf("SlackInteractivityReplyTimeout = %v, want %v", got, want)
	}
	if got, want := to.SlackInteractivityDecisionTimeout(), 1700*time.Millisecond; got != want {
		t.Errorf("SlackInteractivityDecisionTimeout() = %v, want %v", got, want)
	}
	if got := to.SlackInteractivityDecisionTimeout() + to.SlackInteractivityReplyTimeout; got != to.SlackInteractivityAckTimeout {
		t.Errorf("decision share + reply budget = %v, want exactly SlackInteractivityAckTimeout = %v", got, to.SlackInteractivityAckTimeout)
	}

	const link = "SlackInteractivityAckTimeout - SlackInteractivityReplyTimeout > SlackInteractivityIdentityFetchTimeout"
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		chain  string // exactly one *TimeoutInvariantError with this Chain
		field  string // or exactly one *TimeoutMustBePositiveError naming this field
	}{
		{name: "the shipped defaults hold", mutate: func(*platform.Timeouts) {}},
		{name: "an identity fetch just inside the decision's share is accepted", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityIdentityFetchTimeout = to.SlackInteractivityDecisionTimeout() - time.Millisecond
		}},
		{name: "an identity fetch as long as the decision's share", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityIdentityFetchTimeout = to.SlackInteractivityDecisionTimeout()
		}, chain: link},
		{name: "a reply budget that leaves the identity fetch no room", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityReplyTimeout = to.SlackInteractivityAckTimeout - to.SlackInteractivityIdentityFetchTimeout
		}, chain: link},
		{name: "a reply budget as long as the whole window", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityReplyTimeout = to.SlackInteractivityAckTimeout
		}, chain: link},
		{name: "a window that leaves the identity fetch no room", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityAckTimeout = to.SlackInteractivityReplyTimeout + to.SlackInteractivityIdentityFetchTimeout
		}, chain: link},
		{name: "a zero reply budget cancels every reply", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityReplyTimeout = 0
		}, field: "SlackInteractivityReplyTimeout"},
		{name: "a negative reply budget", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityReplyTimeout = -time.Millisecond
		}, field: "SlackInteractivityReplyTimeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.chain == "" && tc.field == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			if len(errs) != 1 {
				t.Fatalf("Validate() reported %d errors, want exactly one (chain %q, field %q): %v", len(errs), tc.chain, tc.field, err)
			}
			var inv *platform.TimeoutInvariantError
			var pos *platform.TimeoutMustBePositiveError
			switch {
			case tc.chain != "" && errors.As(errs[0], &inv) && inv.Chain == tc.chain:
			case tc.field != "" && errors.As(errs[0], &pos) && pos.Field == tc.field:
			default:
				t.Fatalf("Validate() = %v, want only the broken link (chain %q, field %q)", err, tc.chain, tc.field)
			}
		})
	}
}

// TestValidate_SlackInstallationTeamLookupTimeout pins §13.2's lookup of
// the installation's own Slack workspace: the shipped 10s budget, strictly
// longer than either profile-email attempt's budget (the Events API's
// retried one and the click's single one), each broken link reported alone.
// A lookup no longer than an attempt would fail at exactly the latency the
// attempt tolerates, and no Slack email would ever read as verified.
func TestValidate_SlackInstallationTeamLookupTimeout(t *testing.T) {
	t.Parallel()

	if got, want := platform.DefaultTimeouts().SlackInstallationTeamLookupTimeout, 10*time.Second; got != want {
		t.Errorf("SlackInstallationTeamLookupTimeout = %v, want %v", got, want)
	}

	const (
		eventsLink = "SlackInstallationTeamLookupTimeout > IdentityEmailFetchTimeout"
		clickLink  = "SlackInstallationTeamLookupTimeout > SlackInteractivityIdentityFetchTimeout"
	)
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		chains []string // the *TimeoutInvariantError chains Validate must report, and no other error
	}{
		{name: "the shipped defaults hold", mutate: func(*platform.Timeouts) {}},
		{name: "a lookup just longer than both attempts is accepted", mutate: func(to *platform.Timeouts) {
			to.SlackInstallationTeamLookupTimeout = max(to.IdentityEmailFetchTimeout, to.SlackInteractivityIdentityFetchTimeout) + time.Millisecond
		}},
		{name: "a lookup as long as an Events API attempt", mutate: func(to *platform.Timeouts) {
			to.SlackInteractivityIdentityFetchTimeout = to.IdentityEmailFetchTimeout - time.Millisecond
			to.SlackInstallationTeamLookupTimeout = to.IdentityEmailFetchTimeout
		}, chains: []string{eventsLink}},
		{name: "a lookup as long as a click's attempt", mutate: func(to *platform.Timeouts) {
			to.IdentityEmailFetchTimeout = to.SlackInteractivityIdentityFetchTimeout - time.Millisecond
			to.SlackInstallationTeamLookupTimeout = to.SlackInteractivityIdentityFetchTimeout
		}, chains: []string{clickLink}},
		{name: "a zero lookup budget", mutate: func(to *platform.Timeouts) {
			to.SlackInstallationTeamLookupTimeout = 0
		}, chains: []string{eventsLink, clickLink}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			if len(errs) != len(tc.chains) {
				t.Fatalf("Validate() reported %d errors, want %d (%v): %v", len(errs), len(tc.chains), tc.chains, err)
			}
			for i, chain := range tc.chains {
				var inv *platform.TimeoutInvariantError
				if !errors.As(errs[i], &inv) || inv.Chain != chain {
					t.Errorf("Validate() error %d = %v, want the broken link %q", i, errs[i], chain)
				}
			}
		})
	}
}

// TestValidate_IdentityEmailEvidenceMaxAge pins how long §13.2's email
// evidence counts: the shipped 45 days, positive, and longer than a sign-in
// session by MinTimeoutMargin, so the evidence of someone who keeps using
// the web app never lapses before their next sign-in. Each broken rule is
// reported, and nothing else.
func TestValidate_IdentityEmailEvidenceMaxAge(t *testing.T) {
	t.Parallel()

	if got, want := platform.DefaultTimeouts().IdentityEmailEvidenceMaxAge, 45*24*time.Hour; got != want {
		t.Errorf("IdentityEmailEvidenceMaxAge = %v, want %v", got, want)
	}

	const (
		sessionLink = "IdentityEmailEvidenceMaxAge > UserSessionTTL"
		positive    = "IdentityEmailEvidenceMaxAge"
	)
	type want struct {
		chain string // a *TimeoutInvariantError with this chain
		field string // a *TimeoutMustBePositiveError for this field
	}
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   []want
	}{
		{name: "the shipped defaults hold", mutate: func(*platform.Timeouts) {}},
		{name: "a limit one margin longer than a session is accepted", mutate: func(to *platform.Timeouts) {
			to.IdentityEmailEvidenceMaxAge = to.UserSessionTTL + platform.MinTimeoutMargin
		}},
		{name: "a limit just short of one margin longer than a session", mutate: func(to *platform.Timeouts) {
			to.IdentityEmailEvidenceMaxAge = to.UserSessionTTL + platform.MinTimeoutMargin - time.Nanosecond
		}, want: []want{{chain: sessionLink}}},
		{name: "a limit as long as a session", mutate: func(to *platform.Timeouts) {
			to.IdentityEmailEvidenceMaxAge = to.UserSessionTTL
		}, want: []want{{chain: sessionLink}}},
		{name: "a session longer than the limit", mutate: func(to *platform.Timeouts) {
			to.UserSessionTTL = to.IdentityEmailEvidenceMaxAge + time.Hour
		}, want: []want{{chain: sessionLink}}},
		{name: "a zero limit", mutate: func(to *platform.Timeouts) {
			to.IdentityEmailEvidenceMaxAge = 0
		}, want: []want{{field: positive}, {chain: sessionLink}}},
		{name: "a negative limit", mutate: func(to *platform.Timeouts) {
			to.IdentityEmailEvidenceMaxAge = -time.Hour
		}, want: []want{{field: positive}, {chain: sessionLink}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			var errs []error
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				errs = joined.Unwrap()
			} else if err != nil {
				errs = []error{err}
			}
			if len(errs) != len(tc.want) {
				t.Fatalf("Validate() reported %d errors, want %d (%+v): %v", len(errs), len(tc.want), tc.want, err)
			}
			for i, w := range tc.want {
				var inv *platform.TimeoutInvariantError
				var pos *platform.TimeoutMustBePositiveError
				switch {
				case w.chain != "" && errors.As(errs[i], &inv) && inv.Chain == w.chain:
				case w.field != "" && errors.As(errs[i], &pos) && pos.Field == w.field:
				default:
					t.Errorf("Validate() error %d = %v, want %+v", i, errs[i], w)
				}
			}
		})
	}
}

// TestDefaultTimeouts_GitHubAppMintFinishesBeforeCredentialFetch pins the
// order of two bounds on one request. The sandbox's credential helper
// (internal/sandboxagent/credentials.CPClient) gives up on the control
// plane after CredentialFetchTimeout; the control plane's ScmCredentials
// bounds its GitHub App mint by GitHubAppMintTimeout. The mint -- plus the
// handler's own database reads and response, the headroom below -- must
// end first, or a slow or failing mint reaches the sandbox only as its own
// timeout, never as the answer the control plane was about to give.
func TestDefaultTimeouts_GitHubAppMintFinishesBeforeCredentialFetch(t *testing.T) {
	t.Parallel()

	// What the handler does besides the mint: a handful of indexed reads
	// on the request path, the response write, and the network between
	// the two processes.
	const handlerHeadroom = 2 * time.Second

	to := platform.DefaultTimeouts()
	if to.GitHubAppMintTimeout+handlerHeadroom > to.CredentialFetchTimeout {
		t.Fatalf("GitHubAppMintTimeout (%v) + handler headroom (%v) = %v, want <= CredentialFetchTimeout (%v): the control plane must answer before the sandbox gives up",
			to.GitHubAppMintTimeout, handlerHeadroom, to.GitHubAppMintTimeout+handlerHeadroom, to.CredentialFetchTimeout)
	}
	if to.GitHubAppMintTimeout <= 0 {
		t.Fatalf("GitHubAppMintTimeout = %v, want a positive bound", to.GitHubAppMintTimeout)
	}
}

// TestValidate_PostgresVersionCheckTimeout pins the bound on boot's read of
// the Postgres server's version (technical plan §5.1): the shipped 15 s,
// refused at zero or below, and accepted at any positive value.
func TestValidate_PostgresVersionCheckTimeout(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().PostgresVersionCheckTimeout; got != 15*time.Second {
		t.Fatalf("DefaultTimeouts().PostgresVersionCheckTimeout = %v, want 15s", got)
	}

	for _, tc := range []struct {
		name    string
		value   time.Duration
		refused bool
	}{
		{name: "zero", value: 0, refused: true},
		{name: "negative", value: -time.Second, refused: true},
		{name: "one millisecond", value: time.Millisecond},
		{name: "a minute", value: time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			to.PostgresVersionCheckTimeout = tc.value
			err := to.Validate()
			if !tc.refused {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var pos *platform.TimeoutMustBePositiveError
			if !errors.As(err, &pos) || pos.Field != "PostgresVersionCheckTimeout" {
				t.Fatalf("Validate() = %v, want PostgresVersionCheckTimeout refused as non-positive", err)
			}
		})
	}
}

// TestValidate_StopDescendantWalkTimeout pins the bound on a stop's work
// after the named session's commit (technical plan §3.3): the shipped 8s,
// refused at zero or below and at or past ShutdownGracePeriod (a detached
// walk would outlast a draining server), and not tied to
// ActorHydrateTimeout, which may be set above it (the wakes follow the
// walk).
func TestValidate_StopDescendantWalkTimeout(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().StopDescendantWalkTimeout; got != 8*time.Second {
		t.Fatalf("DefaultTimeouts().StopDescendantWalkTimeout = %v, want 8s", got)
	}

	for _, tc := range []struct {
		name      string
		walk      func(platform.Timeouts) time.Duration
		wantField string
		wantChain string
	}{
		{name: "zero", walk: func(platform.Timeouts) time.Duration { return 0 }, wantField: "StopDescendantWalkTimeout"},
		{name: "negative", walk: func(platform.Timeouts) time.Duration { return -time.Second }, wantField: "StopDescendantWalkTimeout"},
		{name: "at ShutdownGracePeriod", walk: func(to platform.Timeouts) time.Duration { return to.ShutdownGracePeriod }, wantChain: "ShutdownGracePeriod > StopDescendantWalkTimeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			to.StopDescendantWalkTimeout = tc.walk(to)
			err := to.Validate()
			if tc.wantField != "" {
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
				return
			}
			var inv *platform.TimeoutInvariantError
			if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
				t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
			}
		})
	}

	to := platform.DefaultTimeouts()
	to.StopDescendantWalkTimeout = to.ShutdownGracePeriod - time.Millisecond
	if err := to.Validate(); err != nil {
		t.Fatalf("StopDescendantWalkTimeout just below ShutdownGracePeriod: Validate() = %v, want nil", err)
	}
	to = platform.DefaultTimeouts()
	to.ActorHydrateTimeout = to.StopDescendantWalkTimeout + time.Second
	if err := to.Validate(); err != nil {
		t.Fatalf("ActorHydrateTimeout above StopDescendantWalkTimeout: Validate() = %v, want nil -- the wakes follow the walk", err)
	}
}

// TestValidate_OutboxShutdownRecording pins the three settings of §5.1's
// shutdown rule for the outbox: the shipped values (3s, 45s, 3), the record
// bound refused at zero or below and at or past ShutdownGracePeriod (the
// write would hold the process past its grace), the settle delay refused
// below OutboxClaimDuration (a repeat could run before a cut request
// lands), and the interruption bound refused below one (every interruption
// would count). Each broken setting yields its own error, and each
// boundary that still holds is accepted.
func TestValidate_OutboxShutdownRecording(t *testing.T) {
	t.Parallel()

	defaults := platform.DefaultTimeouts()
	if got := defaults.OutboxShutdownRecordTimeout; got != 3*time.Second {
		t.Fatalf("DefaultTimeouts().OutboxShutdownRecordTimeout = %v, want 3s", got)
	}
	if got := defaults.OutboxMaxConsecutiveInterruptions; got != 3 {
		t.Fatalf("DefaultTimeouts().OutboxMaxConsecutiveInterruptions = %d, want 3", got)
	}
	if got := defaults.OutboxInterruptedSettleDelay; got != 45*time.Second {
		t.Fatalf("DefaultTimeouts().OutboxInterruptedSettleDelay = %v, want 45s", got)
	}

	for _, tc := range []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantField string // a *TimeoutMustBePositiveError naming this field
		wantChain string // or a *TimeoutInvariantError with this chain
		wantCount string // or a *CountMustBePositiveError naming this field
	}{
		{name: "record bound zero", mutate: func(to *platform.Timeouts) { to.OutboxShutdownRecordTimeout = 0 }, wantField: "OutboxShutdownRecordTimeout"},
		{name: "record bound negative", mutate: func(to *platform.Timeouts) { to.OutboxShutdownRecordTimeout = -time.Second }, wantField: "OutboxShutdownRecordTimeout"},
		{name: "record bound at ShutdownGracePeriod", mutate: func(to *platform.Timeouts) { to.OutboxShutdownRecordTimeout = to.ShutdownGracePeriod }, wantChain: "ShutdownGracePeriod > OutboxShutdownRecordTimeout"},
		{name: "interruption bound zero", mutate: func(to *platform.Timeouts) { to.OutboxMaxConsecutiveInterruptions = 0 }, wantCount: "OutboxMaxConsecutiveInterruptions"},
		{name: "interruption bound negative", mutate: func(to *platform.Timeouts) { to.OutboxMaxConsecutiveInterruptions = -1 }, wantCount: "OutboxMaxConsecutiveInterruptions"},
		{name: "record bound just below the grace", mutate: func(to *platform.Timeouts) {
			to.OutboxShutdownRecordTimeout = to.ShutdownGracePeriod - time.Millisecond
		}},
		{name: "interruption bound one", mutate: func(to *platform.Timeouts) { to.OutboxMaxConsecutiveInterruptions = 1 }},
		{name: "settle delay below the claim lapse", mutate: func(to *platform.Timeouts) {
			to.OutboxInterruptedSettleDelay = to.OutboxClaimDuration - time.Millisecond
		}, wantChain: "OutboxInterruptedSettleDelay >= OutboxClaimDuration"},
		{name: "claim lapse raised past the settle delay", mutate: func(to *platform.Timeouts) {
			to.OutboxClaimDuration = to.OutboxInterruptedSettleDelay + time.Second
		}, wantChain: "OutboxInterruptedSettleDelay >= OutboxClaimDuration"},
		{name: "settle delay equal to the claim lapse", mutate: func(to *platform.Timeouts) {
			to.OutboxInterruptedSettleDelay = to.OutboxClaimDuration
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			switch {
			case tc.wantField != "":
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			case tc.wantCount != "":
				var cnt *platform.CountMustBePositiveError
				if !errors.As(err, &cnt) || cnt.Field != tc.wantCount {
					t.Fatalf("Validate() = %v, want %s refused as below one", err, tc.wantCount)
				}
			default:
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
			}
		})
	}
}

// TestValidate_StopGrace pins StopGrace (technical plan §3.3's stop): the
// shipped 30s, refused at zero or below, and refused unless TurnDeadline
// exceeds it by MinTimeoutMargin -- a stopped turn in flight must be
// cancelled by the stop, never timed out by its own deadline first.
func TestValidate_StopGrace(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().StopGrace; got != 30*time.Second {
		t.Fatalf("DefaultTimeouts().StopGrace = %v, want 30s", got)
	}

	for _, tc := range []struct {
		name      string
		grace     func(platform.Timeouts) time.Duration
		wantField string
		wantChain string
	}{
		{name: "zero", grace: func(platform.Timeouts) time.Duration { return 0 }, wantField: "StopGrace"},
		{name: "negative", grace: func(platform.Timeouts) time.Duration { return -time.Second }, wantField: "StopGrace"},
		{name: "at TurnDeadline", grace: func(to platform.Timeouts) time.Duration { return to.TurnDeadline }, wantChain: "TurnDeadline > StopGrace"},
		{name: "within the margin below TurnDeadline", grace: func(to platform.Timeouts) time.Duration {
			return to.TurnDeadline - platform.MinTimeoutMargin + time.Second
		}, wantChain: "TurnDeadline > StopGrace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			to.StopGrace = tc.grace(to)
			err := to.Validate()
			if tc.wantField != "" {
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
				return
			}
			var inv *platform.TimeoutInvariantError
			if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
				t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
			}
		})
	}

	to := platform.DefaultTimeouts()
	to.StopGrace = to.TurnDeadline - platform.MinTimeoutMargin
	if err := to.Validate(); err != nil {
		t.Fatalf("StopGrace exactly MinTimeoutMargin below TurnDeadline: Validate() = %v, want nil", err)
	}
}

// TestValidate_PromptResendWindow pins PromptResendWindow (technical plan
// §3.3's prompt receipts): the shipped 10m, refused at zero or below,
// refused unless TurnDeadline exceeds it by MinTimeoutMargin -- a re-sent
// prompt keeps budget before a deadline its re-send never re-arms -- and
// refused unless it exceeds, by MinTimeoutMargin, the slowest path from a
// replica that died after its dispatch commit to a same-gen ready on
// another replica: ActorLockServerReapTime plus
// SandboxWSReconnectMaxBackoff plus ActorHydrateTimeout. Since
// ReenqueueBudgetFloor sits between it and TurnDeadline, a window raised
// to TurnDeadline's margin is refused through the floor unless the floor
// is raised with it.
func TestValidate_PromptResendWindow(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().PromptResendWindow; got != 10*time.Minute {
		t.Fatalf("DefaultTimeouts().PromptResendWindow = %v, want 10m", got)
	}

	takeover := func(to platform.Timeouts) time.Duration {
		return to.ActorLockServerReapTime() + to.SandboxWSReconnectMaxBackoff + to.ActorHydrateTimeout
	}
	const takeoverChain = "PromptResendWindow > ActorLockServerReapTime + SandboxWSReconnectMaxBackoff + ActorHydrateTimeout"
	for _, tc := range []struct {
		name      string
		window    func(platform.Timeouts) time.Duration
		floor     func(platform.Timeouts) time.Duration
		wantField string
		wantChain string
	}{
		{name: "zero", window: func(platform.Timeouts) time.Duration { return 0 }, wantField: "PromptResendWindow"},
		{name: "negative", window: func(platform.Timeouts) time.Duration { return -time.Second }, wantField: "PromptResendWindow"},
		{name: "at TurnDeadline", window: func(to platform.Timeouts) time.Duration { return to.TurnDeadline }, wantChain: "TurnDeadline > PromptResendWindow"},
		{name: "within the margin below TurnDeadline", window: func(to platform.Timeouts) time.Duration {
			return to.TurnDeadline - platform.MinTimeoutMargin + time.Second
		}, wantChain: "TurnDeadline > PromptResendWindow"},
		{name: "at the takeover path", window: takeover, wantChain: takeoverChain},
		{name: "within the margin above the takeover path", window: func(to platform.Timeouts) time.Duration {
			return takeover(to) + platform.MinTimeoutMargin - time.Second
		}, wantChain: takeoverChain},
		{name: "exactly the margin below TurnDeadline, the floor left below it", window: func(to platform.Timeouts) time.Duration {
			return to.TurnDeadline - platform.MinTimeoutMargin
		}, wantChain: "ReenqueueBudgetFloor > PromptResendWindow"},
		{name: "exactly the margin below a floor exactly the margin below TurnDeadline", window: func(to platform.Timeouts) time.Duration {
			return to.TurnDeadline - 2*platform.MinTimeoutMargin
		}, floor: func(to platform.Timeouts) time.Duration {
			return to.TurnDeadline - platform.MinTimeoutMargin
		}},
		{name: "exactly the margin above the takeover path", window: func(to platform.Timeouts) time.Duration {
			return takeover(to) + platform.MinTimeoutMargin
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			to.PromptResendWindow = tc.window(to)
			if tc.floor != nil {
				to.ReenqueueBudgetFloor = tc.floor(to)
			}
			err := to.Validate()
			switch {
			case tc.wantField != "":
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			default:
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
			}
		})
	}
}

// TestValidate_ReenqueueBudgetFloor covers every Validate link of the
// least budget a turn in flight must have left to be re-sent to a newer
// gen (technical plan §3.3's turn recovery, §35.4): the shipped 11
// minutes, PromptResendWindow plus MinTimeoutMargin rounded up to the
// next whole minute; positive; above PromptResendWindow by
// MinTimeoutMargin; and below TurnDeadline by MinTimeoutMargin. Each case
// reports exactly the violations listed, so a link that is dropped or
// that fires on its neighbour's value fails here.
func TestValidate_ReenqueueBudgetFloor(t *testing.T) {
	t.Parallel()

	to := platform.DefaultTimeouts()
	if got := to.ReenqueueBudgetFloor; got != 11*time.Minute {
		t.Fatalf("DefaultTimeouts().ReenqueueBudgetFloor = %v, want 11m", got)
	}
	if derived := (to.PromptResendWindow + platform.MinTimeoutMargin + time.Minute - 1).Truncate(time.Minute); to.ReenqueueBudgetFloor != derived {
		t.Fatalf("ReenqueueBudgetFloor = %v, want %v: PromptResendWindow plus MinTimeoutMargin, rounded up to the next whole minute", to.ReenqueueBudgetFloor, derived)
	}
	const (
		windowLink   = "ReenqueueBudgetFloor > PromptResendWindow"
		deadlineLink = "TurnDeadline > ReenqueueBudgetFloor"
	)
	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   []string
	}{
		{name: "the defaults", mutate: func(*platform.Timeouts) {}},
		{name: "zero", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = 0
		}, want: []string{"positive: ReenqueueBudgetFloor", windowLink}},
		{name: "negative", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = -time.Second
		}, want: []string{"positive: ReenqueueBudgetFloor", windowLink}},
		{name: "at PromptResendWindow", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = to.PromptResendWindow
		}, want: []string{windowLink}},
		{name: "within the margin above PromptResendWindow", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = to.PromptResendWindow + platform.MinTimeoutMargin - time.Second
		}, want: []string{windowLink}},
		{name: "exactly the margin above PromptResendWindow", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = to.PromptResendWindow + platform.MinTimeoutMargin
		}},
		{name: "a window raised past the floor", mutate: func(to *platform.Timeouts) {
			to.PromptResendWindow = to.ReenqueueBudgetFloor
		}, want: []string{windowLink}},
		{name: "at TurnDeadline", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = to.TurnDeadline
		}, want: []string{deadlineLink}},
		{name: "within the margin below TurnDeadline", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = to.TurnDeadline - platform.MinTimeoutMargin + time.Second
		}, want: []string{deadlineLink}},
		{name: "exactly the margin below TurnDeadline", mutate: func(to *platform.Timeouts) {
			to.ReenqueueBudgetFloor = to.TurnDeadline - platform.MinTimeoutMargin
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertViolations(t, tc.mutate, tc.want)
		})
	}
}

// TestValidate_PromptResendMaxPerTurn pins PromptResendMaxPerTurn
// (technical plan §3.3's prompt receipts): the shipped 3, refused at zero
// or below -- a cap of zero would never re-send a lost prompt -- and one
// accepted.
func TestValidate_PromptResendMaxPerTurn(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().PromptResendMaxPerTurn; got != 3 {
		t.Fatalf("DefaultTimeouts().PromptResendMaxPerTurn = %d, want 3", got)
	}
	for _, tc := range []struct {
		name    string
		max     int
		refused bool
	}{
		{name: "zero", max: 0, refused: true},
		{name: "negative", max: -1, refused: true},
		{name: "one", max: 1, refused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			to.PromptResendMaxPerTurn = tc.max
			err := to.Validate()
			var cnt *platform.CountMustBePositiveError
			refused := errors.As(err, &cnt) && cnt.Field == "PromptResendMaxPerTurn"
			if refused != tc.refused {
				t.Fatalf("Validate() = %v, want PromptResendMaxPerTurn refused = %v", err, tc.refused)
			}
			if !tc.refused && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestValidate_ReviewContextMoveMaxConsecutive pins how many automatic
// review attempts of one pull request in a row may meet a moved context
// before the automatic re-review gives up (technical plan §24.9): the
// shipped 3, refused below one -- zero would drop every request at its
// first move -- and accepted at one.
func TestValidate_ReviewContextMoveMaxConsecutive(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().ReviewContextMoveMaxConsecutive; got != 3 {
		t.Fatalf("DefaultTimeouts().ReviewContextMoveMaxConsecutive = %d, want 3", got)
	}
	for _, tc := range []struct {
		name    string
		value   int
		refused bool
	}{
		{name: "zero", value: 0, refused: true},
		{name: "negative", value: -1, refused: true},
		{name: "one", value: 1},
		{name: "the shipped three", value: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			to.ReviewContextMoveMaxConsecutive = tc.value
			err := to.Validate()
			if !tc.refused {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var cnt *platform.CountMustBePositiveError
			if !errors.As(err, &cnt) || cnt.Field != "ReviewContextMoveMaxConsecutive" {
				t.Fatalf("Validate() = %v, want ReviewContextMoveMaxConsecutive refused as below one", err)
			}
		})
	}
}

// TestValidate_ReviewRetriggerHoldBackstop pins how far ahead the re-review
// debounce re-arms itself while it holds (technical plan §24.9): the
// shipped ten minutes, and each link -- above the claim window, above the
// debounce's own quiet window, below TurnDeadline -- refused when either
// side moves past the other, and accepted at exactly MinTimeoutMargin.
func TestValidate_ReviewRetriggerHoldBackstop(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().ReviewRetriggerHoldBackstop; got != 10*time.Minute {
		t.Fatalf("DefaultTimeouts().ReviewRetriggerHoldBackstop = %v, want 10m0s", got)
	}

	for _, tc := range []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string // the broken link, or "" for valid
	}{
		{name: "backstop at the claim window", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerHoldBackstop = to.TimerClaimDuration
		}, wantChain: "ReviewRetriggerHoldBackstop > TimerClaimDuration"},
		{name: "claim window raised past the backstop", mutate: func(to *platform.Timeouts) {
			to.TimerClaimDuration = to.ReviewRetriggerHoldBackstop + time.Minute
		}, wantChain: "ReviewRetriggerHoldBackstop > TimerClaimDuration"},
		{name: "backstop exactly the margin above the claim window", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerHoldBackstop = to.TimerClaimDuration + platform.MinTimeoutMargin
			to.ReviewRetriggerDebounce = to.TimerClaimDuration
		}},
		{name: "backstop at the debounce window", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerHoldBackstop = to.ReviewRetriggerDebounce
		}, wantChain: "ReviewRetriggerHoldBackstop > ReviewRetriggerDebounce"},
		{name: "debounce window raised past the backstop", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerDebounce = to.ReviewRetriggerHoldBackstop + time.Minute
		}, wantChain: "ReviewRetriggerHoldBackstop > ReviewRetriggerDebounce"},
		{name: "backstop exactly the margin above the debounce window", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerHoldBackstop = to.ReviewRetriggerDebounce + platform.MinTimeoutMargin
		}},
		{name: "backstop at the turn deadline", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerHoldBackstop = to.TurnDeadline
		}, wantChain: "TurnDeadline > ReviewRetriggerHoldBackstop"},
		{name: "turn deadline lowered past the backstop", mutate: func(to *platform.Timeouts) {
			to.TurnDeadline = to.ReviewRetriggerHoldBackstop - time.Minute
		}, wantChain: "TurnDeadline > ReviewRetriggerHoldBackstop"},
		{name: "backstop exactly the margin below the turn deadline", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerHoldBackstop = to.TurnDeadline - platform.MinTimeoutMargin
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.wantChain == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			found := false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					var inv *platform.TimeoutInvariantError
					if errors.As(e, &inv) && inv.Chain == tc.wantChain {
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("Validate() = %v, want the broken link %q among its errors", err, tc.wantChain)
			}
		})
	}
}

// TestValidate_AutonomyFreezeRecheckInterval pins how soon an automatic
// action the autonomy freeze held is looked at again (technical plan
// §40.2): the shipped minute, and each link refused when either side moves
// past the other -- above the claim window, accepted at exactly
// MinTimeoutMargin; at or below the re-review hold's backstop, an ordering
// accepted at equality.
func TestValidate_AutonomyFreezeRecheckInterval(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().AutonomyFreezeRecheckInterval; got != time.Minute {
		t.Fatalf("DefaultTimeouts().AutonomyFreezeRecheckInterval = %v, want 1m0s", got)
	}

	for _, tc := range []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string // the broken link, or "" for valid
	}{
		{name: "recheck at the claim window", mutate: func(to *platform.Timeouts) {
			to.AutonomyFreezeRecheckInterval = to.TimerClaimDuration
		}, wantChain: "AutonomyFreezeRecheckInterval > TimerClaimDuration"},
		{name: "claim window raised past the recheck", mutate: func(to *platform.Timeouts) {
			to.TimerClaimDuration = to.AutonomyFreezeRecheckInterval + time.Second
		}, wantChain: "AutonomyFreezeRecheckInterval > TimerClaimDuration"},
		{name: "recheck exactly the margin above the claim window", mutate: func(to *platform.Timeouts) {
			to.AutonomyFreezeRecheckInterval = to.TimerClaimDuration + platform.MinTimeoutMargin
		}},
		{name: "recheck past the hold's backstop", mutate: func(to *platform.Timeouts) {
			to.AutonomyFreezeRecheckInterval = to.ReviewRetriggerHoldBackstop + time.Second
		}, wantChain: "ReviewRetriggerHoldBackstop >= AutonomyFreezeRecheckInterval"},
		{name: "backstop lowered past the recheck", mutate: func(to *platform.Timeouts) {
			to.ReviewRetriggerHoldBackstop = to.AutonomyFreezeRecheckInterval - time.Second
		}, wantChain: "ReviewRetriggerHoldBackstop >= AutonomyFreezeRecheckInterval"},
		{name: "recheck equal to the backstop", mutate: func(to *platform.Timeouts) {
			to.AutonomyFreezeRecheckInterval = to.ReviewRetriggerHoldBackstop
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.wantChain == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			found := false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					var inv *platform.TimeoutInvariantError
					if errors.As(e, &inv) && inv.Chain == tc.wantChain {
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("Validate() = %v, want the broken link %q among its errors", err, tc.wantChain)
			}
		})
	}
}

// TestValidate_DispatchRetryBackoff pins the durable dispatch trigger's
// retry after a failed evaluation (technical plan §2): the shipped bounds
// (one minute, one hour), and each link -- the shortest delay above the
// claim window, the longest above ActorIdleTTL and above the shortest --
// refused when either side moves past the other, and accepted at exactly
// MinTimeoutMargin.
func TestValidate_DispatchRetryBackoff(t *testing.T) {
	t.Parallel()

	defaults := platform.DefaultTimeouts()
	if defaults.DispatchRetryBackoff != time.Minute || defaults.DispatchRetryBackoffMax != time.Hour {
		t.Fatalf("DefaultTimeouts() dispatch retry backoff = %v..%v, want 1m0s..1h0m0s", defaults.DispatchRetryBackoff, defaults.DispatchRetryBackoffMax)
	}

	for _, tc := range []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string // the broken link, or "" for valid
	}{
		{name: "shortest at the claim window", mutate: func(to *platform.Timeouts) {
			to.DispatchRetryBackoff = to.TimerClaimDuration
		}, wantChain: "DispatchRetryBackoff > TimerClaimDuration"},
		{name: "claim window raised past the shortest", mutate: func(to *platform.Timeouts) {
			to.TimerClaimDuration = to.DispatchRetryBackoff + time.Minute
		}, wantChain: "DispatchRetryBackoff > TimerClaimDuration"},
		{name: "shortest exactly the margin above the claim window", mutate: func(to *platform.Timeouts) {
			to.DispatchRetryBackoff = to.TimerClaimDuration + platform.MinTimeoutMargin
		}},
		{name: "longest at the idle TTL", mutate: func(to *platform.Timeouts) {
			to.DispatchRetryBackoffMax = to.ActorIdleTTL
		}, wantChain: "DispatchRetryBackoffMax > ActorIdleTTL"},
		{name: "idle TTL raised past the longest", mutate: func(to *platform.Timeouts) {
			to.ActorIdleTTL = to.DispatchRetryBackoffMax + time.Minute
		}, wantChain: "DispatchRetryBackoffMax > ActorIdleTTL"},
		{name: "longest exactly the margin above the idle TTL", mutate: func(to *platform.Timeouts) {
			to.DispatchRetryBackoffMax = to.ActorIdleTTL + platform.MinTimeoutMargin
		}},
		{name: "shortest raised to the longest", mutate: func(to *platform.Timeouts) {
			to.DispatchRetryBackoff = to.DispatchRetryBackoffMax
		}, wantChain: "DispatchRetryBackoffMax > DispatchRetryBackoff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.wantChain == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			found := false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					var inv *platform.TimeoutInvariantError
					if errors.As(e, &inv) && inv.Chain == tc.wantChain {
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("Validate() = %v, want the broken link %q among its errors", err, tc.wantChain)
			}
		})
	}
}

// TestValidate_UnknownTimerBounds pins the bounds on a timer kind this
// binary does not know (technical plan §2): the shipped values (a 30-minute
// rolling-deploy ceiling, a one-hour grace, a 10-minute backoff, deletion at
// 24 hours of age), the ceiling refused at zero or below, and each of the
// three links -- the grace above the ceiling, the backoff above the claim
// window, the deletion bound above the grace -- refused when either side
// moves past the other, and accepted at exactly MinTimeoutMargin.
func TestValidate_UnknownTimerBounds(t *testing.T) {
	t.Parallel()

	defaults := platform.DefaultTimeouts()
	for _, tc := range []struct {
		field string
		got   time.Duration
		want  time.Duration
	}{
		{"RollingDeployCeiling", defaults.RollingDeployCeiling, 30 * time.Minute},
		{"UnknownTimerGrace", defaults.UnknownTimerGrace, time.Hour},
		{"UnknownTimerBackoff", defaults.UnknownTimerBackoff, 10 * time.Minute},
		{"UnknownTimerDeleteAfter", defaults.UnknownTimerDeleteAfter, 24 * time.Hour},
	} {
		if tc.got != tc.want {
			t.Errorf("DefaultTimeouts().%s = %v, want %v", tc.field, tc.got, tc.want)
		}
	}

	for _, tc := range []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantField string // a *TimeoutMustBePositiveError naming this field
		wantChain string // or a *TimeoutInvariantError with this chain; neither: valid
	}{
		{name: "ceiling zero", mutate: func(to *platform.Timeouts) { to.RollingDeployCeiling = 0 }, wantField: "RollingDeployCeiling"},
		{name: "ceiling negative", mutate: func(to *platform.Timeouts) { to.RollingDeployCeiling = -time.Minute }, wantField: "RollingDeployCeiling"},
		{name: "grace at the ceiling", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerGrace = to.RollingDeployCeiling
		}, wantChain: "UnknownTimerGrace > RollingDeployCeiling"},
		{name: "ceiling raised past the grace", mutate: func(to *platform.Timeouts) {
			to.RollingDeployCeiling = to.UnknownTimerGrace + time.Minute
		}, wantChain: "UnknownTimerGrace > RollingDeployCeiling"},
		{name: "grace within the margin above the ceiling", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerGrace = to.RollingDeployCeiling + platform.MinTimeoutMargin - time.Second
		}, wantChain: "UnknownTimerGrace > RollingDeployCeiling"},
		{name: "grace exactly the margin above the ceiling", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerGrace = to.RollingDeployCeiling + platform.MinTimeoutMargin
		}},
		{name: "backoff at the claim window", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerBackoff = to.TimerClaimDuration
		}, wantChain: "UnknownTimerBackoff > TimerClaimDuration"},
		{name: "claim window raised past the backoff", mutate: func(to *platform.Timeouts) {
			to.TimerClaimDuration = to.UnknownTimerBackoff + time.Minute
		}, wantChain: "UnknownTimerBackoff > TimerClaimDuration"},
		{name: "backoff exactly the margin above the claim window", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerBackoff = to.TimerClaimDuration + platform.MinTimeoutMargin
		}},
		{name: "deletion at the grace", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerDeleteAfter = to.UnknownTimerGrace
		}, wantChain: "UnknownTimerDeleteAfter > UnknownTimerGrace"},
		{name: "grace raised past the deletion bound", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerGrace = to.UnknownTimerDeleteAfter + time.Hour
		}, wantChain: "UnknownTimerDeleteAfter > UnknownTimerGrace"},
		{name: "deletion exactly the margin above the grace", mutate: func(to *platform.Timeouts) {
			to.UnknownTimerDeleteAfter = to.UnknownTimerGrace + platform.MinTimeoutMargin
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			switch {
			case tc.wantField != "":
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			default:
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
			}
		})
	}
}

// TestSandboxLifetimeFor_EveryKindAndUnknown pins the one read of a sandbox
// kind's lifetime (technical plan §35.2): each named kind gets its own
// field, a kind this binary does not name gets the shorter of the two, and
// the shipped defaults are both ProviderHardCap.
func TestSandboxLifetimeFor_EveryKindAndUnknown(t *testing.T) {
	t.Parallel()

	defaults := platform.DefaultTimeouts()
	for _, kind := range sandbox.AllLifetimeKinds() {
		if got := defaults.SandboxLifetimeFor(kind); got != defaults.ProviderHardCap {
			t.Errorf("DefaultTimeouts().SandboxLifetimeFor(%q) = %v, want ProviderHardCap %v", kind, got, defaults.ProviderHardCap)
		}
	}
	if defaults.SandboxLifetime != 2*time.Hour || defaults.ReviewSandboxLifetime != 2*time.Hour {
		t.Errorf("DefaultTimeouts() lifetimes = %v (default), %v (review), want 2h each",
			defaults.SandboxLifetime, defaults.ReviewSandboxLifetime)
	}

	const unknown = sandbox.LifetimeKind("automation")
	tests := []struct {
		name            string
		defaultLifetime time.Duration
		reviewLifetime  time.Duration
		kind            sandbox.LifetimeKind
		want            time.Duration
	}{
		{"default kind", 110 * time.Minute, 100 * time.Minute, sandbox.LifetimeKindDefault, 110 * time.Minute},
		{"review kind", 110 * time.Minute, 100 * time.Minute, sandbox.LifetimeKindReview, 100 * time.Minute},
		{"unknown kind, review shorter", 110 * time.Minute, 100 * time.Minute, unknown, 100 * time.Minute},
		{"unknown kind, default shorter", 95 * time.Minute, 100 * time.Minute, unknown, 95 * time.Minute},
		{"empty kind", 95 * time.Minute, 100 * time.Minute, "", 95 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			to.SandboxLifetime = tc.defaultLifetime
			to.ReviewSandboxLifetime = tc.reviewLifetime
			if got := to.SandboxLifetimeFor(tc.kind); got != tc.want {
				t.Errorf("SandboxLifetimeFor(%q) = %v, want %v", tc.kind, got, tc.want)
			}
		})
	}
}

// timeoutViolations is every violation Validate reports, one string each:
// a broken link by its chain, a non-positive field as "positive: FIELD",
// a fraction of a second as "whole seconds: FIELD".
func timeoutViolations(t *testing.T, err error) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	if err == nil {
		return got
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("Validate() error %v does not support errors.Join unwrapping", err)
	}
	for _, e := range joined.Unwrap() {
		var inv *platform.TimeoutInvariantError
		var pos *platform.TimeoutMustBePositiveError
		var whole *platform.TimeoutMustBeWholeSecondsError
		switch {
		case errors.As(e, &inv):
			got[inv.Chain] = true
		case errors.As(e, &pos):
			got["positive: "+pos.Field] = true
		case errors.As(e, &whole):
			got["whole seconds: "+whole.Field] = true
		default:
			got["other: "+e.Error()] = true
		}
	}
	return got
}

// TestValidate_SandboxLifetime covers every Validate link of a sandbox
// kind's lifetime (technical plan §35.2, §5.4): at or below ProviderHardCap
// with no margin, since nothing tells the provider a lifetime; above
// SupervisorTurnCap, and above FirstConnectBudget plus
// BootEvidenceFallback, by MinTimeoutMargin; positive; and whole seconds,
// the unit the sandbox row persists. Each case reports exactly the
// violations listed, so a link that is dropped or that fires on its
// neighbour's value fails here.
func TestValidate_SandboxLifetime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   []string
	}{
		{name: "the defaults, each at ProviderHardCap", mutate: func(*platform.Timeouts) {}},
		{name: "AboveProviderHardCap, review", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = to.ProviderHardCap + time.Second
		}, want: []string{"ProviderHardCap >= SandboxLifetimeFor(review)"}},
		{name: "AboveProviderHardCap, default", mutate: func(to *platform.Timeouts) {
			to.SandboxLifetime = to.ProviderHardCap + time.Minute
		}, want: []string{"ProviderHardCap >= SandboxLifetimeFor(default)"}},
		{name: "below ProviderHardCap", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = 100 * time.Minute
			to.SandboxLifetime = 110 * time.Minute
		}},
		{name: "NotAboveSupervisorTurnCap, within the margin", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = to.SupervisorTurnCap + platform.MinTimeoutMargin - time.Second
		}, want: []string{"SandboxLifetimeFor(review) > SupervisorTurnCap"}},
		{name: "NotAboveSupervisorTurnCap, default", mutate: func(to *platform.Timeouts) {
			to.SandboxLifetime = to.SupervisorTurnCap
		}, want: []string{"SandboxLifetimeFor(default) > SupervisorTurnCap"}},
		{name: "exactly the margin above SupervisorTurnCap", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = to.SupervisorTurnCap + platform.MinTimeoutMargin
		}},
		{name: "NotAboveBootFallback", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = 100 * time.Minute
			to.BootEvidenceFallback = to.ReviewSandboxLifetime - to.FirstConnectBudget
		}, want: []string{
			"SandboxLifetimeFor(review) > FirstConnectBudget + BootEvidenceFallback",
			// Too short for the slowest boot is too short for it on top of
			// the rotation threshold (TestValidate_RotationRunwayFloor).
			"SandboxLifetimeFor(review) > RotationThreshold(review) + FirstConnectBudget + BootEvidenceFallback",
		}},
		{name: "FractionalSeconds", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = 100*time.Minute + 500*time.Millisecond
		}, want: []string{"whole seconds: SandboxLifetimeFor(review)"}},
		{name: "Zero", mutate: func(to *platform.Timeouts) {
			to.SandboxLifetime = 0
		}, want: []string{
			"positive: SandboxLifetimeFor(default)",
			"SandboxLifetimeFor(default) > SupervisorTurnCap",
			"SandboxLifetimeFor(default) > FirstConnectBudget + BootEvidenceFallback",
			"SandboxLifetimeFor(default) > RotationThreshold(default) + FirstConnectBudget + BootEvidenceFallback",
		}},
		{name: "negative", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = -time.Hour
		}, want: []string{
			"positive: SandboxLifetimeFor(review)",
			"SandboxLifetimeFor(review) > SupervisorTurnCap",
			"SandboxLifetimeFor(review) > FirstConnectBudget + BootEvidenceFallback",
			"SandboxLifetimeFor(review) > RotationThreshold(review) + FirstConnectBudget + BootEvidenceFallback",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			got := timeoutViolations(t, to.Validate())
			want := map[string]bool{}
			for _, w := range tc.want {
				want[w] = true
			}
			if !maps.Equal(got, want) {
				t.Errorf("Validate() violations = %v, want %v", slices.Sorted(maps.Keys(got)), tc.want)
			}
		})
	}
}

// assertViolations runs Validate on the defaults as mutate changes them and
// fails unless it reports exactly want (timeoutViolations' strings).
func assertViolations(t *testing.T, mutate func(*platform.Timeouts), want []string) {
	t.Helper()
	to := platform.DefaultTimeouts()
	mutate(&to)
	got := timeoutViolations(t, to.Validate())
	wantSet := map[string]bool{}
	for _, w := range want {
		wantSet[w] = true
	}
	if !maps.Equal(got, wantSet) {
		t.Errorf("Validate() violations = %v, want %v", slices.Sorted(maps.Keys(got)), want)
	}
}

// TestValidate_RotationRunwayFloor covers every Validate link of the
// runway gate's floor (technical plan §35.3): the shipped 13 minutes;
// positive; above an open delivery and then the rotation's snapshot wait
// by MinTimeoutMargin, and so is each kind's threshold, the floor or a
// sixth of the kind's lifetime, whichever is less; and each kind's
// lifetime above its threshold and the slowest boot allowed, so a
// replacement starts above its own threshold. Each case reports exactly
// the violations listed, so a link that is dropped or that fires on its
// neighbour's value fails here.
func TestValidate_RotationRunwayFloor(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().RotationRunwayFloor; got != 13*time.Minute {
		t.Fatalf("DefaultTimeouts().RotationRunwayFloor = %v, want 13m", got)
	}
	const floorLink = "RotationRunwayFloor > MCPStatusDeliveryWindow + RotationSnapshotWait"
	thresholdLink := func(kind sandbox.LifetimeKind) string {
		return "RotationThreshold(" + string(kind) + ") > MCPStatusDeliveryWindow + RotationSnapshotWait"
	}
	tests := []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   []string
	}{
		{name: "the defaults", mutate: func(*platform.Timeouts) {}},
		{name: "Zero", mutate: func(to *platform.Timeouts) {
			to.RotationRunwayFloor = 0
		}, want: []string{
			"positive: RotationRunwayFloor", floorLink,
			thresholdLink(sandbox.LifetimeKindDefault), thresholdLink(sandbox.LifetimeKindReview),
		}},
		{name: "NotAboveDeliveryPlusSnapshotWait", mutate: func(to *platform.Timeouts) {
			to.RotationRunwayFloor = to.MCPStatusDeliveryWindow + to.RotationSnapshotWait + platform.MinTimeoutMargin - time.Second
		}, want: []string{floorLink, thresholdLink(sandbox.LifetimeKindDefault), thresholdLink(sandbox.LifetimeKindReview)}},
		{name: "exactly the margin above the delivery and the wait", mutate: func(to *platform.Timeouts) {
			to.RotationRunwayFloor = to.MCPStatusDeliveryWindow + to.RotationSnapshotWait + platform.MinTimeoutMargin
		}},
		{name: "a delivery window raised past the floor", mutate: func(to *platform.Timeouts) {
			to.MCPStatusDeliveryWindow = to.RotationRunwayFloor
		}, want: []string{floorLink, thresholdLink(sandbox.LifetimeKindDefault), thresholdLink(sandbox.LifetimeKindReview)}},
		{name: "a floor above a sixth of the lifetime is capped there, and the cap is feasible", mutate: func(to *platform.Timeouts) {
			to.RotationRunwayFloor = 25 * time.Minute
		}},
		// The floor clears the delivery and the wait, but a sixth of the
		// review kind's shorter lifetime, its threshold, does not.
		{name: "ThresholdPerKindInfeasible", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = 110 * time.Minute // a sixth: 18m20s
			to.MCPStatusDeliveryWindow = 16 * time.Minute
			to.RotationRunwayFloor = 19 * time.Minute
		}, want: []string{thresholdLink(sandbox.LifetimeKindReview)}},
		// The review kind's lifetime clears the slowest boot allowed, but not
		// that boot on top of its threshold: its replacement would start
		// below its own threshold and rotate at once.
		{name: "RotationLoop", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = 100 * time.Minute
			to.BootEvidenceFallback = 85 * time.Minute
		}, want: []string{"SandboxLifetimeFor(review) > RotationThreshold(review) + FirstConnectBudget + BootEvidenceFallback"}},
		{name: "RotationLoop, exactly the margin", mutate: func(to *platform.Timeouts) {
			to.ReviewSandboxLifetime = 100 * time.Minute
			to.BootEvidenceFallback = to.ReviewSandboxLifetime - to.RotationRunwayFloor - to.FirstConnectBudget - platform.MinTimeoutMargin
		}},
		// A floor above a sixth of the review lifetime: the loop link is
		// measured from the capped threshold, 16m40s, never the 25m floor,
		// which would refuse the first case of the pair.
		{name: "RotationLoop, the capped threshold, exactly the margin", mutate: func(to *platform.Timeouts) {
			to.RotationRunwayFloor = 25 * time.Minute
			to.ReviewSandboxLifetime = 100 * time.Minute
			to.BootEvidenceFallback = to.ReviewSandboxLifetime - to.ReviewSandboxLifetime/6 - to.FirstConnectBudget - platform.MinTimeoutMargin
		}},
		{name: "RotationLoop, the capped threshold, a second short", mutate: func(to *platform.Timeouts) {
			to.RotationRunwayFloor = 25 * time.Minute
			to.ReviewSandboxLifetime = 100 * time.Minute
			to.BootEvidenceFallback = to.ReviewSandboxLifetime - to.ReviewSandboxLifetime/6 - to.FirstConnectBudget - platform.MinTimeoutMargin + time.Second
		}, want: []string{"SandboxLifetimeFor(review) > RotationThreshold(review) + FirstConnectBudget + BootEvidenceFallback"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertViolations(t, tc.mutate, tc.want)
		})
	}
}

// TestValidate_RotationSnapshotWait covers every Validate link of how long
// a rotation waits for its snapshot (technical plan §35.3): the shipped 2
// minutes; positive; above the snapshot command's write and the agent's
// mint call by MinTimeoutMargin; and, through the floor's link, never so
// long that the floor no longer covers it.
func TestValidate_RotationSnapshotWait(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().RotationSnapshotWait; got != 2*time.Minute {
		t.Fatalf("DefaultTimeouts().RotationSnapshotWait = %v, want 2m", got)
	}
	const waitLink = "RotationSnapshotWait > SnapshotMintTimeout + SandboxCommandSendTimeout"
	tests := []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   []string
	}{
		{name: "the defaults", mutate: func(*platform.Timeouts) {}},
		{name: "Zero", mutate: func(to *platform.Timeouts) {
			to.RotationSnapshotWait = 0
		}, want: []string{"positive: RotationSnapshotWait", waitLink}},
		{name: "NotAboveMintPlusSend", mutate: func(to *platform.Timeouts) {
			to.RotationSnapshotWait = to.SnapshotMintTimeout + to.SandboxCommandSendTimeout + platform.MinTimeoutMargin - time.Second
		}, want: []string{waitLink}},
		{name: "exactly the margin above the mint and the send", mutate: func(to *platform.Timeouts) {
			to.RotationSnapshotWait = to.SnapshotMintTimeout + to.SandboxCommandSendTimeout + platform.MinTimeoutMargin
		}},
		{name: "a mint timeout raised past the wait", mutate: func(to *platform.Timeouts) {
			to.SnapshotMintTimeout = to.RotationSnapshotWait
		}, want: []string{waitLink, "SnapshotReportWait > SnapshotMintTimeout + SandboxCommandSendTimeout"}},
		{name: "raised past the floor's room", mutate: func(to *platform.Timeouts) {
			to.RotationSnapshotWait = 3 * time.Minute
		}, want: []string{
			"RotationRunwayFloor > MCPStatusDeliveryWindow + RotationSnapshotWait",
			"RotationThreshold(default) > MCPStatusDeliveryWindow + RotationSnapshotWait",
			"RotationThreshold(review) > MCPStatusDeliveryWindow + RotationSnapshotWait",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertViolations(t, tc.mutate, tc.want)
		})
	}
}

// TestValidate_SnapshotReportWait covers every Validate link of the bound
// on a snapshot that is not a rotation's (technical plan §35.3,
// sandbox.EvaluateRunway's rows 7 to 7d): the shipped 2 minutes; positive;
// above an idle agent's answer to the snapshot command by MinTimeoutMargin,
// with the boundary at exactly the margin accepted; and independent of the
// heartbeat budget, whose silence the gate reads after the wait. Each case
// reports exactly the violations listed.
func TestValidate_SnapshotReportWait(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().SnapshotReportWait; got != 2*time.Minute {
		t.Fatalf("DefaultTimeouts().SnapshotReportWait = %v, want 2m", got)
	}
	const answerLink = "SnapshotReportWait > SnapshotMintTimeout + SandboxCommandSendTimeout"
	tests := []struct {
		name   string
		mutate func(*platform.Timeouts)
		want   []string
	}{
		{name: "the shipped value", mutate: func(*platform.Timeouts) {}},
		{name: "zero", mutate: func(to *platform.Timeouts) { to.SnapshotReportWait = 0 },
			want: []string{"positive: SnapshotReportWait", answerLink}},
		{name: "negative", mutate: func(to *platform.Timeouts) { to.SnapshotReportWait = -time.Second },
			want: []string{"positive: SnapshotReportWait", answerLink}},
		{name: "exactly the margin above the mint and the send", mutate: func(to *platform.Timeouts) {
			to.SnapshotReportWait = to.SnapshotMintTimeout + to.SandboxCommandSendTimeout + platform.MinTimeoutMargin
		}},
		{name: "a second short of the mint and the send's margin", mutate: func(to *platform.Timeouts) {
			to.SnapshotReportWait = to.SnapshotMintTimeout + to.SandboxCommandSendTimeout + platform.MinTimeoutMargin - time.Second
		}, want: []string{answerLink}},
		{name: "a mint timeout raised past the wait", mutate: func(to *platform.Timeouts) {
			to.SnapshotMintTimeout = to.SnapshotReportWait
		}, want: []string{answerLink, "RotationSnapshotWait > SnapshotMintTimeout + SandboxCommandSendTimeout"}},
		{name: "below the heartbeat budget is allowed: silence is read after the wait", mutate: func(to *platform.Timeouts) {
			to.SnapshotReportWait = to.SnapshotMintTimeout + to.SandboxCommandSendTimeout + platform.MinTimeoutMargin
			to.SteadyHeartbeatBudget = 3 * time.Minute
		}},
		{name: "independent of the rotation's wait", mutate: func(to *platform.Timeouts) {
			to.SnapshotReportWait = 10 * time.Minute
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertViolations(t, tc.mutate, tc.want)
		})
	}
}

// The two read-only rules on Timeouts fields, shared by the module scans
// below and by TestReadOnlyScans_CatchKnownViolations, which runs each over
// known violations so a rule widened until it allows them fails.
var (
	// lifetimeFields are read only in Timeouts.SandboxLifetimeFor.
	lifetimeFields      = map[string]bool{"SandboxLifetime": true, "ReviewSandboxLifetime": true}
	lifetimeReadAllowed = func(_ string, inPlatform bool, fn string) bool {
		return inPlatform && fn == "Timeouts.SandboxLifetimeFor"
	}
	// rotationFields are read only in Timeouts.Validate and in the session
	// actor's runway gate, internal/app/sessionactor/runway.go.
	rotationFields      = map[string]bool{"RotationRunwayFloor": true, "RotationSnapshotWait": true}
	rotationReadAllowed = func(rel string, inPlatform bool, fn string) bool {
		return (inPlatform && fn == "Timeouts.Validate") || filepath.ToSlash(rel) == "internal/app/sessionactor/runway.go"
	}
)

// TestSandboxLifetimeFieldsAreReadOnlyInPlatform is the source half of
// "the per-session-type lifetime lives in one place" (technical plan
// §35.2): SandboxLifetime and ReviewSandboxLifetime are read in one
// function, Timeouts.SandboxLifetimeFor, and every caller asks it, so a
// kind's lifetime -- the shorter-of-the-two fallback for an unknown kind
// included -- is decided there alone. It parses every non-test Go file of
// the module (node_modules, testdata and .git aside) and fails on:
//
//   - a selector naming either field anywhere but inside
//     SandboxLifetimeFor in internal/platform -- outside the package, or a
//     second reader inside it, such as another getter;
//   - a string literal equal to either field's name anywhere but inside
//     SandboxLifetimeFor, the way reflection reads a field by name
//     (FieldByName);
//   - a file that imports reflect and names Timeouts, since reflection
//     over the struct can read the fields without naming them.
//
// DefaultTimeouts sets the fields as composite-literal keys, which are not
// selectors, and a test may set them as a deployment's configuration
// would. It does not see a read through unsafe, or a whole Timeouts value
// serialised and parsed back (encoding/json, fmt's %+v).
func TestSandboxLifetimeFieldsAreReadOnlyInPlatform(t *testing.T) {
	t.Parallel()

	scanned, readWhereAllowed := scanTimeoutFieldReads(t, lifetimeFields, lifetimeReadAllowed,
		"read a sandbox kind's lifetime through platform.Timeouts.SandboxLifetimeFor only (technical plan §35.2)")
	// SandboxLifetimeFor reads both fields: a near-empty scan, or a getter
	// that reads neither, means the scan is broken.
	if scanned < 500 || !readWhereAllowed["SandboxLifetime"] || !readWhereAllowed["ReviewSandboxLifetime"] {
		t.Fatalf("scanned %d files, and SandboxLifetimeFor reads %v: the scan is broken", scanned, readWhereAllowed)
	}
}

// TestRotationFieldsAreReadOnlyInPlatform is the source half of "the floor
// lives in platform/timeouts.go and nowhere else" (technical plan §35.3,
// §11): RotationRunwayFloor and RotationSnapshotWait are read in two
// places only, Timeouts.Validate, which checks them, and the session
// actor's runway gate (internal/app/sessionactor/runway.go), which hands
// them to sandbox.EvaluateRunway. Any other reader fails here: a copy of
// the floor kept elsewhere, a gate wired elsewhere, and a platform method
// that would hand either field to another package alike; so do a read by
// name and reflection over Timeouts (scanTimeoutFieldReads). A further
// reader is a deliberate change to rotationReadAllowed.
// TestReadOnlyScans_CatchKnownViolations runs the rule over known
// violations of each kind.
func TestRotationFieldsAreReadOnlyInPlatform(t *testing.T) {
	t.Parallel()

	scanned, readWhereAllowed := scanTimeoutFieldReads(t, rotationFields, rotationReadAllowed,
		"read the runway gate's floor and snapshot wait only in platform.Timeouts.Validate and the session actor's runway gate, internal/app/sessionactor/runway.go (technical plan §35.3)")
	// Validate reads both fields: a near-empty scan, or a Validate that
	// reads neither, means the scan is broken.
	if scanned < 500 || !readWhereAllowed["RotationRunwayFloor"] || !readWhereAllowed["RotationSnapshotWait"] {
		t.Fatalf("scanned %d files, and the allowed readers read %v: the scan is broken", scanned, readWhereAllowed)
	}
}

// TestReadOnlyScans_CatchKnownViolations runs each read-only rule, through
// the same per-file check the module scans use (fieldReadViolations), over
// source parsed here: every known violation is reported, and every
// sanctioned read is not. A module scan alone only proves the tree is
// clean, which a rule allowing everything, or a check seeing nothing,
// would prove too.
func TestReadOnlyScans_CatchKnownViolations(t *testing.T) {
	t.Parallel()

	const (
		platformFile = "internal/platform/fixture.go"
		actorFile    = "internal/app/sessionactor/fixture.go"
		gateFile     = "internal/app/sessionactor/runway.go"
	)
	type rule struct {
		fields  map[string]bool
		allowed func(rel string, inPlatform bool, fn string) bool
	}
	rotation := rule{rotationFields, rotationReadAllowed}
	lifetime := rule{lifetimeFields, lifetimeReadAllowed}
	tests := []struct {
		name          string
		rule          rule
		rel, src      string
		wantViolation bool
	}{
		{"rotation: a platform method handing the floor to another package", rotation, platformFile,
			`package platform; func (t Timeouts) RunwayFloor() time.Duration { return t.RotationRunwayFloor }`, true},
		{"rotation: another platform function reading the wait", rotation, platformFile,
			`package platform; func wait(t Timeouts) time.Duration { return t.RotationSnapshotWait }`, true},
		{"rotation: a platform package-level read", rotation, platformFile,
			`package platform; var floor = DefaultTimeouts().RotationRunwayFloor`, true},
		{"rotation: a gate wired in another session actor file", rotation, actorFile,
			`package sessionactor; func (a *Actor) floor() time.Duration { return a.timeouts.RotationRunwayFloor }`, true},
		{"rotation: the name as a string outside the readers", rotation, actorFile,
			"package sessionactor; var name = `RotationSnapshotWait`", true},
		{"rotation: reflection over Timeouts", rotation, "internal/app/fixture/fixture.go",
			`package fixture; import "reflect"; var v = reflect.ValueOf(platform.Timeouts{})`, true},
		{"rotation: Validate reads both, by selector and by name", rotation, platformFile,
			`package platform; func (t Timeouts) Validate() error { _ = t.RotationRunwayFloor; _ = "RotationSnapshotWait"; return nil }`, false},
		{"rotation: the runway gate reads both", rotation, gateFile,
			`package sessionactor; func (a *Actor) gate() { _ = a.timeouts.RotationRunwayFloor; _ = a.timeouts.RotationSnapshotWait }`, false},
		{"lifetime: a second getter in platform", lifetime, platformFile,
			`package platform; func (t Timeouts) Review() time.Duration { return t.ReviewSandboxLifetime }`, true},
		{"lifetime: the name as a string in platform outside the getter", lifetime, platformFile,
			`package platform; var name = "SandboxLifetime"`, true},
		{"lifetime: a reader in the runway gate", lifetime, gateFile,
			`package sessionactor; func (a *Actor) gate() { _ = a.timeouts.SandboxLifetime }`, true},
		{"lifetime: the getter reads both", lifetime, platformFile,
			`package platform; func (t Timeouts) SandboxLifetimeFor(k string) time.Duration { return min(t.SandboxLifetime, t.ReviewSandboxLifetime) }`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			file, err := parser.ParseFile(token.NewFileSet(), tc.rel, tc.src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse the fixture: %v", err)
			}
			inPlatform := filepath.Dir(tc.rel) == "internal/platform"
			got := fieldReadViolations(file, tc.rel, inPlatform, tc.rule.fields, tc.rule.allowed, map[string]bool{})
			if (len(got) > 0) != tc.wantViolation {
				t.Errorf("violations = %q, want a violation: %v", got, tc.wantViolation)
			}
		})
	}
}

// scanTimeoutFieldReads parses every non-test Go file of the module
// (node_modules, testdata and .git aside) and reports, with rule, every
// violation fieldReadViolations finds in it. It returns how many files it
// parsed and which fields a selector read where allowed, for its caller's
// check that the scan is not broken.
func scanTimeoutFieldReads(t *testing.T, fields map[string]bool, allowed func(rel string, inPlatform bool, fn string) bool, rule string) (int, map[string]bool) {
	t.Helper()

	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	platformDir := filepath.Dir(self)
	root := platformDir
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("go.mod not found above internal/platform")
		}
		root = parent
	}

	scanned := 0
	readWhereAllowed := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		scanned++
		rel, _ := filepath.Rel(root, path)
		for _, v := range fieldReadViolations(file, rel, filepath.Dir(path) == platformDir, fields, allowed, readWhereAllowed) {
			t.Errorf("%s: %s", v, rule)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan the module: %v", err)
	}
	return scanned, readWhereAllowed
}

// fieldReadViolations reports, for one parsed file, each of:
//
//   - a selector naming one of fields where allowed(rel, inPlatform, fn)
//     is false -- rel the file's path from the module root, inPlatform
//     whether it is in internal/platform, fn the function it is declared
//     in, "Recv.Name" for a method and "" outside any;
//   - a string literal equal to a field's name where allowed is false,
//     the way reflection reads a field by name (FieldByName) -- where a
//     read is allowed, such a string is an error message naming the field;
//   - the file importing reflect and naming Timeouts, since reflection
//     over the struct can read the fields without naming them.
//
// It records in readWhereAllowed each field a selector read where allowed.
func fieldReadViolations(file *ast.File, rel string, inPlatform bool, fields map[string]bool, allowed func(rel string, inPlatform bool, fn string) bool, readWhereAllowed map[string]bool) []string {
	var violations []string
	importsReflect := false
	for _, imp := range file.Imports {
		if imp.Path.Value == `"reflect"` {
			importsReflect = true
		}
	}
	namesTimeouts := false

	// inspect walks n, declared in function fn ("" outside any).
	inspect := func(n ast.Node, fn string) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if n.Sel.Name == "Timeouts" {
					namesTimeouts = true
				}
				if !fields[n.Sel.Name] {
					return true
				}
				if allowed(rel, inPlatform, fn) {
					readWhereAllowed[n.Sel.Name] = true
					return true
				}
				violations = append(violations, fmt.Sprintf("%s names .%s in %q", rel, n.Sel.Name, fn))
			case *ast.Ident:
				if n.Name == "Timeouts" {
					namesTimeouts = true
				}
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if v, err := strconv.Unquote(n.Value); err == nil && fields[v] && !allowed(rel, inPlatform, fn) {
						violations = append(violations, fmt.Sprintf("%s has the string %s: a field read by name, as reflection does, bypasses the rule", rel, n.Value))
					}
				}
			}
			return true
		})
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			inspect(decl, "")
			continue
		}
		name := fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) == 1 {
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			if id, ok := recv.(*ast.Ident); ok {
				name = id.Name + "." + name
			}
		}
		inspect(fn, name)
	}
	if importsReflect && namesTimeouts {
		violations = append(violations, fmt.Sprintf("%s imports reflect and names Timeouts: reflection over the struct can read the fields around the rule", rel))
	}
	return violations
}

// TestValidate_SessionGuardNoticeHold pins how long the session guard holds
// a crossing's notice while its caller replies on the session's own channel
// (technical plan §40.1): the shipped two minutes and ten seconds, and the
// hold refused unless it outlasts every reply that may withdraw it -- the
// code host's, the chat surface's, the issue tracker's -- accepted at
// exactly MinTimeoutMargin above each.
func TestValidate_SessionGuardNoticeHold(t *testing.T) {
	t.Parallel()

	defaults := platform.DefaultTimeouts()
	if defaults.SessionGuardNoticeHold != 2*time.Minute || defaults.SessionGuardReplyTimeout != 10*time.Second {
		t.Fatalf("defaults = hold %v, reply %v; want 2m0s and 10s", defaults.SessionGuardNoticeHold, defaults.SessionGuardReplyTimeout)
	}

	for _, tc := range []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string // the broken link, or "" for valid
	}{
		{name: "hold at the code host's reply bound", mutate: func(to *platform.Timeouts) {
			to.SessionGuardNoticeHold = to.SessionGuardReplyTimeout
		}, wantChain: "SessionGuardNoticeHold > SessionGuardReplyTimeout"},
		{name: "chat surface's reply bound raised past the hold", mutate: func(to *platform.Timeouts) {
			to.SlackAckTimeout = to.SessionGuardNoticeHold
		}, wantChain: "SessionGuardNoticeHold > SlackAckTimeout"},
		{name: "issue tracker's reply bound raised past the hold", mutate: func(to *platform.Timeouts) {
			to.LinearOutboundActivityTimeout = to.SessionGuardNoticeHold + time.Second
		}, wantChain: "SessionGuardNoticeHold > LinearOutboundActivityTimeout"},
		{name: "hold exactly the margin above every reply bound", mutate: func(to *platform.Timeouts) {
			to.SessionGuardNoticeHold = max(to.SessionGuardReplyTimeout, to.SlackAckTimeout, to.LinearOutboundActivityTimeout) + platform.MinTimeoutMargin
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.wantChain == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			found := false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					var inv *platform.TimeoutInvariantError
					if errors.As(e, &inv) && inv.Chain == tc.wantChain {
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("Validate() = %v, want the broken link %q among its errors", err, tc.wantChain)
			}
		})
	}
}

// TestDefaultTimeouts_NoProgressBudgetIsTheOwners pins the no-progress
// budget's defaults (technical plan §40.3's amendment, the owner,
// 2026-12-08): four hours of agent time, 40 turns, $50, converted to the
// guard's budget exactly -- fifty dollars is fifty million micro-dollars.
func TestDefaultTimeouts_NoProgressBudgetIsTheOwners(t *testing.T) {
	t.Parallel()

	defaults := platform.DefaultTimeouts()
	if defaults.NoProgressActiveTime != 4*time.Hour || defaults.NoProgressMaxTurns != 40 || defaults.NoProgressSpendCents != 5000 {
		t.Fatalf("defaults = %v, %d turns, %d cents; want 4h0m0s, 40, 5000", defaults.NoProgressActiveTime, defaults.NoProgressMaxTurns, defaults.NoProgressSpendCents)
	}
	want := sessionguard.NoProgressBudget{ActiveTime: 4 * time.Hour, Turns: 40, Spend: 50_000_000}
	if got := defaults.NoProgressBudget(); got != want {
		t.Fatalf("NoProgressBudget() = %+v, want %+v", got, want)
	}
	odd := defaults
	odd.NoProgressSpendCents = 1
	if got := odd.NoProgressBudget().Spend; got != 10_000 {
		t.Fatalf("one cent = %d micro-dollars, want 10000", got)
	}
}

// TestValidate_NoProgress pins the no-progress budget's Validate links: the
// agent time above TurnDeadline by MinTimeoutMargin, so one whole turn fits
// in a fresh window, accepted at exactly the margin; at least two turns, so
// a person's turn and one automatic follow-up fit; and a spend above zero.
func TestValidate_NoProgress(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		mutate func(*platform.Timeouts)
		check  func(err error) bool // nil: valid
	}{
		{name: "ActiveTimeNotAboveTurnDeadline", mutate: func(to *platform.Timeouts) {
			to.NoProgressActiveTime = to.TurnDeadline
		}, check: func(err error) bool {
			var inv *platform.TimeoutInvariantError
			return errors.As(err, &inv) && inv.Chain == "NoProgressActiveTime > TurnDeadline"
		}},
		{name: "ActiveTimeExactlyTheMarginAboveTurnDeadline", mutate: func(to *platform.Timeouts) {
			to.NoProgressActiveTime = to.TurnDeadline + platform.MinTimeoutMargin
		}},
		{name: "TurnsBelowTwo", mutate: func(to *platform.Timeouts) {
			to.NoProgressMaxTurns = 1
		}, check: func(err error) bool {
			var inv *platform.CountInvariantError
			return errors.As(err, &inv) && inv.Chain == "NoProgressMaxTurns >= 2"
		}},
		{name: "ZeroTurns", mutate: func(to *platform.Timeouts) {
			to.NoProgressMaxTurns = 0
		}, check: func(err error) bool {
			var pos *platform.CountMustBePositiveError
			return errors.As(err, &pos) && pos.Field == "NoProgressMaxTurns"
		}},
		{name: "TwoTurns", mutate: func(to *platform.Timeouts) {
			to.NoProgressMaxTurns = 2
		}},
		{name: "ZeroCents", mutate: func(to *platform.Timeouts) {
			to.NoProgressSpendCents = 0
		}, check: func(err error) bool {
			var pos *platform.CountMustBePositiveError
			return errors.As(err, &pos) && pos.Field == "NoProgressSpendCents"
		}},
		{name: "OneCent", mutate: func(to *platform.Timeouts) {
			to.NoProgressSpendCents = 1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			if tc.check == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			found := false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					if tc.check(e) {
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("Validate() = %v, want this case's error among its errors", err)
			}
		})
	}
}

// TestValidate_GitPushProxyTimeout pins §30.4's one link for the push
// endpoint's request to the code host: it outlasts the sandbox's own git push by
// at least MinTimeoutMargin, and the default holds it exactly.
func TestValidate_GitPushProxyTimeout(t *testing.T) {
	t.Parallel()

	defaults := platform.DefaultTimeouts()
	if defaults.GitPushProxyTimeout != 5*time.Minute+30*time.Second {
		t.Fatalf("default GitPushProxyTimeout = %v, want 5m30s", defaults.GitPushProxyTimeout)
	}
	for _, tc := range []struct {
		name      string
		mutate    func(*platform.Timeouts)
		wantChain string
	}{
		{name: "the default", mutate: func(*platform.Timeouts) {}},
		{name: "exactly the margin above the push", mutate: func(to *platform.Timeouts) {
			to.GitPushProxyTimeout = to.RepoCloneTimeout + platform.MinTimeoutMargin
		}},
		{name: "equal to the push", mutate: func(to *platform.Timeouts) {
			to.GitPushProxyTimeout = to.RepoCloneTimeout
		}, wantChain: "GitPushProxyTimeout > RepoCloneTimeout"},
		{name: "the push raised past it", mutate: func(to *platform.Timeouts) {
			to.RepoCloneTimeout = to.GitPushProxyTimeout
		}, wantChain: "GitPushProxyTimeout > RepoCloneTimeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			found := false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					var inv *platform.TimeoutInvariantError
					if errors.As(e, &inv) && inv.Chain == "GitPushProxyTimeout > RepoCloneTimeout" {
						found = true
					}
				}
			}
			if found != (tc.wantChain != "") {
				t.Fatalf("Validate() = %v; want the broken link %q reported: %v", err, "GitPushProxyTimeout > RepoCloneTimeout", tc.wantChain != "")
			}
		})
	}
}

// TestGitPushProxyTimeoutIsReadOnlyByThePushEndpoint: GitPushProxyTimeout
// is read in two places only, Timeouts.Validate, which checks it, and the
// push endpoint (internal/adapters/inbound/httpapi/gitpush.go), which
// bounds its requests to the code host with it (technical plan §30.4).
func TestGitPushProxyTimeoutIsReadOnlyByThePushEndpoint(t *testing.T) {
	t.Parallel()

	scanned, readWhereAllowed := scanTimeoutFieldReads(t, map[string]bool{"GitPushProxyTimeout": true, "GitPushCommandSectionTimeout": true},
		func(rel string, inPlatform bool, fn string) bool {
			return (inPlatform && fn == "Timeouts.Validate") || filepath.ToSlash(rel) == "internal/adapters/inbound/httpapi/gitpush.go"
		},
		"read GitPushProxyTimeout and GitPushCommandSectionTimeout only in platform.Timeouts.Validate and the push endpoint, internal/adapters/inbound/httpapi/gitpush.go (technical plan §30.4)")
	if scanned < 500 || !readWhereAllowed["GitPushProxyTimeout"] || !readWhereAllowed["GitPushCommandSectionTimeout"] {
		t.Fatalf("scanned %d files, and the allowed readers read %v: the scan is broken", scanned, readWhereAllowed)
	}
}

// TestValidate_GitPushCommandSectionTimeout pins the push endpoint's bound
// on a push's command section (technical plan §30.4): positive, seconds by
// default, and at least MinTimeoutMargin below GitPushProxyTimeout.
func TestValidate_GitPushCommandSectionTimeout(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().GitPushCommandSectionTimeout; got != 30*time.Second {
		t.Fatalf("default GitPushCommandSectionTimeout = %v, want 30s", got)
	}
	const chain = "GitPushProxyTimeout > GitPushCommandSectionTimeout"
	for _, tc := range []struct {
		name         string
		mutate       func(*platform.Timeouts)
		wantChain    bool
		wantPositive bool
	}{
		{name: "the default", mutate: func(*platform.Timeouts) {}},
		{name: "zero", mutate: func(to *platform.Timeouts) { to.GitPushCommandSectionTimeout = 0 }, wantPositive: true},
		{name: "within the margin of the push's bound", mutate: func(to *platform.Timeouts) {
			to.GitPushCommandSectionTimeout = to.GitPushProxyTimeout - platform.MinTimeoutMargin + time.Second
		}, wantChain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.mutate(&to)
			err := to.Validate()
			gotChain, gotPositive := false, false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					var inv *platform.TimeoutInvariantError
					var pos *platform.TimeoutMustBePositiveError
					if errors.As(e, &inv) && inv.Chain == chain {
						gotChain = true
					}
					if errors.As(e, &pos) && pos.Field == "GitPushCommandSectionTimeout" {
						gotPositive = true
					}
				}
			}
			if gotChain != tc.wantChain || gotPositive != tc.wantPositive {
				t.Fatalf("Validate() = %v; chain reported %v (want %v), positive rule reported %v (want %v)", err, gotChain, tc.wantChain, gotPositive, tc.wantPositive)
			}
		})
	}
}

// TestValidate_ControlPlanePushReadyRecheckInterval pins the look-again of
// a turn the control-plane push gate holds for its gen's first ready
// (technical plan §30.4): 10 seconds by default, and Validate refuses zero
// or a negative value, which would arm the dispatch timer due at once,
// over and over.
func TestValidate_ControlPlanePushReadyRecheckInterval(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().ControlPlanePushReadyRecheckInterval; got != 10*time.Second {
		t.Fatalf("default ControlPlanePushReadyRecheckInterval = %v, want 10s", got)
	}
	for _, tc := range []struct {
		name         string
		value        time.Duration
		wantPositive bool
	}{
		{name: "the default", value: 10 * time.Second},
		{name: "one second", value: time.Second},
		{name: "zero", value: 0, wantPositive: true},
		{name: "negative", value: -time.Second, wantPositive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			to.ControlPlanePushReadyRecheckInterval = tc.value
			err := to.Validate()
			gotPositive := false
			if joined, ok := err.(interface{ Unwrap() []error }); ok {
				for _, e := range joined.Unwrap() {
					var pos *platform.TimeoutMustBePositiveError
					if errors.As(e, &pos) && pos.Field == "ControlPlanePushReadyRecheckInterval" {
						gotPositive = true
					}
				}
			}
			if gotPositive != tc.wantPositive {
				t.Fatalf("Validate() = %v; positive rule reported %v, want %v", err, gotPositive, tc.wantPositive)
			}
		})
	}
}

// TestValidate_PiTimeouts: a pi process's reaper must finish its stop
// grace and its sweep before piproc's Stop gives up on it, so
// PiReaperExitTimeout lies strictly above PiStopGrace plus
// PiLeftoverSweepTimeout, and the grace and the sweep are positive; a
// turn's drain of its sub-agents outlasts one reaper's exit, so
// PiSubAgentDrainTimeout lies strictly above PiReaperExitTimeout, and
// never past the control plane's own wait for a stopped turn, so at or
// below StopGrace.
func TestValidate_PiTimeouts(t *testing.T) {
	t.Parallel()

	const chain = "PiReaperExitTimeout > PiStopGrace + PiLeftoverSweepTimeout"
	for _, tc := range []struct {
		name      string
		edit      func(*platform.Timeouts)
		wantField string
		wantChain string
	}{
		{name: "the default", edit: func(*platform.Timeouts) {}},
		{name: "a second above the sum", edit: func(to *platform.Timeouts) {
			to.PiReaperExitTimeout = to.PiStopGrace + to.PiLeftoverSweepTimeout + time.Second
		}},
		{name: "at the sum", edit: func(to *platform.Timeouts) {
			to.PiReaperExitTimeout = to.PiStopGrace + to.PiLeftoverSweepTimeout
		}, wantChain: chain},
		{name: "a longer sweep", edit: func(to *platform.Timeouts) {
			to.PiLeftoverSweepTimeout = to.PiReaperExitTimeout
		}, wantChain: chain},
		{name: "a longer grace", edit: func(to *platform.Timeouts) {
			to.PiStopGrace = to.PiReaperExitTimeout
		}, wantChain: chain},
		{name: "no sweep", edit: func(to *platform.Timeouts) { to.PiLeftoverSweepTimeout = 0 }, wantField: "PiLeftoverSweepTimeout"},
		{name: "no grace", edit: func(to *platform.Timeouts) { to.PiStopGrace = 0 }, wantField: "PiStopGrace"},
		{name: "no sweep pause", edit: func(to *platform.Timeouts) { to.PiSweepPause = 0 }, wantField: "PiSweepPause"},
		{name: "a sweep pause as long as the sweep", edit: func(to *platform.Timeouts) {
			to.PiSweepPause = to.PiLeftoverSweepTimeout
		}, wantChain: "PiLeftoverSweepTimeout > PiSweepPause"},
		{name: "no reaping interval", edit: func(to *platform.Timeouts) { to.PiZombieReapInterval = 0 }, wantField: "PiZombieReapInterval"},
		{name: "a reaping interval as long as the reaper's exit", edit: func(to *platform.Timeouts) {
			to.PiZombieReapInterval = to.PiReaperExitTimeout
		}, wantChain: "PiReaperExitTimeout > PiZombieReapInterval"},
		{name: "a drain a second above the reaper's exit", edit: func(to *platform.Timeouts) {
			to.PiSubAgentDrainTimeout = to.PiReaperExitTimeout + time.Second
		}},
		{name: "a drain as long as the reaper's exit", edit: func(to *platform.Timeouts) {
			to.PiSubAgentDrainTimeout = to.PiReaperExitTimeout
		}, wantChain: "PiSubAgentDrainTimeout > PiReaperExitTimeout"},
		{name: "no drain", edit: func(to *platform.Timeouts) { to.PiSubAgentDrainTimeout = 0 },
			wantChain: "PiSubAgentDrainTimeout > PiReaperExitTimeout"},
		{name: "a drain as long as StopGrace", edit: func(to *platform.Timeouts) {
			to.PiSubAgentDrainTimeout = to.StopGrace
		}},
		{name: "a drain a second past StopGrace", edit: func(to *platform.Timeouts) {
			to.PiSubAgentDrainTimeout = to.StopGrace + time.Second
		}, wantChain: "StopGrace >= PiSubAgentDrainTimeout"},
		{name: "a ten-minute drain", edit: func(to *platform.Timeouts) {
			to.PiSubAgentDrainTimeout = 10 * time.Minute
		}, wantChain: "StopGrace >= PiSubAgentDrainTimeout"},
		{name: "a StopGrace shorter than the drain", edit: func(to *platform.Timeouts) {
			to.StopGrace = to.PiSubAgentDrainTimeout - time.Second
		}, wantChain: "StopGrace >= PiSubAgentDrainTimeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.edit(&to)
			err := to.Validate()
			switch {
			case tc.wantField != "":
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			case err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestValidate_ProcessOutputWaitDelay: the bound on a credentialed
// process's output is 2s by default, positive, and strictly below the
// stop's grace, so a stop that kills such a process sees it reaped within
// that grace.
func TestValidate_ProcessOutputWaitDelay(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().ProcessOutputWaitDelay; got != 2*time.Second {
		t.Errorf("ProcessOutputWaitDelay = %v, want 2s", got)
	}
	const chain = "ProcessStopGracePeriod > ProcessOutputWaitDelay"
	for _, tc := range []struct {
		name      string
		edit      func(*platform.Timeouts)
		wantField string
		wantChain string
	}{
		{name: "the default", edit: func(*platform.Timeouts) {}},
		{name: "a second below the grace", edit: func(to *platform.Timeouts) {
			to.ProcessOutputWaitDelay = to.ProcessStopGracePeriod - time.Second
		}},
		{name: "as long as the grace", edit: func(to *platform.Timeouts) {
			to.ProcessOutputWaitDelay = to.ProcessStopGracePeriod
		}, wantChain: chain},
		{name: "a grace shorter than the bound", edit: func(to *platform.Timeouts) {
			to.ProcessStopGracePeriod = to.ProcessOutputWaitDelay - time.Millisecond
		}, wantChain: chain},
		{name: "no bound", edit: func(to *platform.Timeouts) { to.ProcessOutputWaitDelay = 0 }, wantField: "ProcessOutputWaitDelay"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.edit(&to)
			err := to.Validate()
			switch {
			case tc.wantField != "":
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			case err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestValidate_ProcessGroupPollInterval: a stop looks at the members a
// leader left behind every 10ms by default, always, and within its grace.
func TestValidate_ProcessGroupPollInterval(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().ProcessGroupPollInterval; got != 10*time.Millisecond {
		t.Errorf("ProcessGroupPollInterval = %v, want 10ms", got)
	}
	never := platform.DefaultTimeouts()
	never.ProcessGroupPollInterval = 0
	var pos *platform.TimeoutMustBePositiveError
	if err := never.Validate(); !errors.As(err, &pos) || pos.Field != "ProcessGroupPollInterval" {
		t.Errorf("Validate() = %v, want a zero ProcessGroupPollInterval refused", err)
	}
	once := platform.DefaultTimeouts()
	once.ProcessGroupPollInterval = once.ProcessStopGracePeriod
	var inv *platform.TimeoutInvariantError
	if err := once.Validate(); !errors.As(err, &inv) || inv.Chain != "ProcessStopGracePeriod > ProcessGroupPollInterval" {
		t.Errorf("Validate() = %v, want an interval as long as the grace refused", err)
	}
}

// TestValidate_AddedModelProbe pins the probe's bounds (technical plan
// §45.3): its deadline outlasts a first turn's boot and own deadline by
// MinTimeoutMargin, its retry cap is at least one, its pump interval and
// backoff are positive, and the defaults hold.
func TestValidate_AddedModelProbe(t *testing.T) {
	t.Parallel()

	const chain = "AddedModelProbeDeadline > FirstConnectBudget + TurnDeadline"
	for _, tc := range []struct {
		name      string
		edit      func(*platform.Timeouts)
		wantField string
		wantCount string
		wantChain string
	}{
		{name: "the default", edit: func(*platform.Timeouts) {}},
		{name: "DeadlineExactlyTheMarginAboveBootAndTurn", edit: func(to *platform.Timeouts) {
			to.AddedModelProbeDeadline = to.FirstConnectBudget + to.TurnDeadline + platform.MinTimeoutMargin
		}},
		{name: "DeadlineNotAboveBootAndTurn", edit: func(to *platform.Timeouts) {
			to.AddedModelProbeDeadline = to.FirstConnectBudget + to.TurnDeadline
		}, wantChain: chain},
		{name: "DeadlineBelowTurnDeadline", edit: func(to *platform.Timeouts) {
			to.AddedModelProbeDeadline = 45 * time.Minute
		}, wantChain: chain},
		{name: "MaxInconclusiveZero", edit: func(to *platform.Timeouts) { to.AddedModelProbeMaxInconclusive = 0 }, wantCount: "AddedModelProbeMaxInconclusive"},
		{name: "MaxInconclusiveOne", edit: func(to *platform.Timeouts) { to.AddedModelProbeMaxInconclusive = 1 }},
		{name: "NoPumpInterval", edit: func(to *platform.Timeouts) { to.AddedModelProbePumpInterval = 0 }, wantField: "AddedModelProbePumpInterval"},
		{name: "NoBackoff", edit: func(to *platform.Timeouts) { to.AddedModelProbeInconclusiveBackoff = 0 }, wantField: "AddedModelProbeInconclusiveBackoff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.edit(&to)
			err := to.Validate()
			switch {
			case tc.wantField != "":
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
			case tc.wantCount != "":
				var pos *platform.CountMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantCount {
					t.Fatalf("Validate() = %v, want %s refused below one", err, tc.wantCount)
				}
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			case err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}

	defaults := platform.DefaultTimeouts()
	if defaults.AddedModelProbePumpInterval != 30*time.Second || defaults.AddedModelProbeDeadline != 90*time.Minute ||
		defaults.AddedModelProbeInconclusiveBackoff != 10*time.Minute || defaults.AddedModelProbeMaxInconclusive != 3 {
		t.Fatalf("defaults %v, %v, %v, %d; want 30s, 1h30m, 10m, 3", defaults.AddedModelProbePumpInterval, defaults.AddedModelProbeDeadline,
			defaults.AddedModelProbeInconclusiveBackoff, defaults.AddedModelProbeMaxInconclusive)
	}
}

// TestValidate_ModelRouterRating pins the model router's two rating
// bounds (technical plan §50.4): both positive, the grace below the call's
// own timeout, and 10 s and 600 ms by default.
func TestValidate_ModelRouterRating(t *testing.T) {
	t.Parallel()

	const chain = "ModelRouterRatingTimeout > ModelRouterRatingGrace"
	for _, tc := range []struct {
		name      string
		edit      func(*platform.Timeouts)
		wantField string
		wantChain string
	}{
		{name: "the default", edit: func(*platform.Timeouts) {}},
		{name: "GraceJustBelowTheTimeout", edit: func(to *platform.Timeouts) {
			to.ModelRouterRatingGrace = to.ModelRouterRatingTimeout - time.Millisecond
		}},
		{name: "GraceEqualToTheTimeout", edit: func(to *platform.Timeouts) { to.ModelRouterRatingGrace = to.ModelRouterRatingTimeout }, wantChain: chain},
		{name: "GraceAboveTheTimeout", edit: func(to *platform.Timeouts) { to.ModelRouterRatingGrace = 2 * to.ModelRouterRatingTimeout }, wantChain: chain},
		{name: "NoTimeout", edit: func(to *platform.Timeouts) { to.ModelRouterRatingTimeout = 0 }, wantField: "ModelRouterRatingTimeout"},
		{name: "NoGrace", edit: func(to *platform.Timeouts) { to.ModelRouterRatingGrace = 0 }, wantField: "ModelRouterRatingGrace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.edit(&to)
			err := to.Validate()
			switch {
			case tc.wantField != "":
				var pos *platform.TimeoutMustBePositiveError
				if !errors.As(err, &pos) || pos.Field != tc.wantField {
					t.Fatalf("Validate() = %v, want %s refused as non-positive", err, tc.wantField)
				}
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			case err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}

	defaults := platform.DefaultTimeouts()
	if defaults.ModelRouterRatingTimeout != 10*time.Second || defaults.ModelRouterRatingGrace != 600*time.Millisecond {
		t.Fatalf("defaults %v, %v; want 10s, 600ms", defaults.ModelRouterRatingTimeout, defaults.ModelRouterRatingGrace)
	}
}

// TestValidate_ModelRouterReadoutWindow pins the model router's readout
// window (technical plan §50.6): positive, 30 days by default, as every
// other platform-wide analytics read.
func TestValidate_ModelRouterReadoutWindow(t *testing.T) {
	t.Parallel()
	defaults := platform.DefaultTimeouts()
	if defaults.ModelRouterReadoutWindow != 30*24*time.Hour || defaults.ModelRouterReadoutWindow != defaults.PlatformAnalyticsWindow {
		t.Fatalf("ModelRouterReadoutWindow = %v, want 30 days, PlatformAnalyticsWindow's", defaults.ModelRouterReadoutWindow)
	}
	for _, window := range []time.Duration{0, -time.Hour} {
		to := platform.DefaultTimeouts()
		to.ModelRouterReadoutWindow = window
		var pos *platform.TimeoutMustBePositiveError
		if err := to.Validate(); !errors.As(err, &pos) || pos.Field != "ModelRouterReadoutWindow" {
			t.Fatalf("Validate() with a window of %v = %v, want ModelRouterReadoutWindow refused as non-positive", window, err)
		}
	}
}

// TestValidate_EvalLiveRunDeadline pins the review bench's live-run
// deadline (technical plan §21.5): at least MinTimeoutMargin above
// TurnDeadline, which each case runs under, and 320 minutes by default.
func TestValidate_EvalLiveRunDeadline(t *testing.T) {
	t.Parallel()

	const chain = "EvalLiveRunDeadline > TurnDeadline"
	for _, tc := range []struct {
		name      string
		edit      func(*platform.Timeouts)
		wantChain bool
	}{
		{name: "the default", edit: func(*platform.Timeouts) {}},
		{name: "exactly the margin above TurnDeadline", edit: func(to *platform.Timeouts) {
			to.EvalLiveRunDeadline = to.TurnDeadline + platform.MinTimeoutMargin
		}},
		{name: "equal to TurnDeadline", edit: func(to *platform.Timeouts) { to.EvalLiveRunDeadline = to.TurnDeadline }, wantChain: true},
		{name: "below TurnDeadline", edit: func(to *platform.Timeouts) { to.EvalLiveRunDeadline = to.TurnDeadline / 2 }, wantChain: true},
		{name: "zero", edit: func(to *platform.Timeouts) { to.EvalLiveRunDeadline = 0 }, wantChain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.edit(&to)
			err := to.Validate()
			if !tc.wantChain {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var inv *platform.TimeoutInvariantError
			if !errors.As(err, &inv) || inv.Chain != chain {
				t.Fatalf("Validate() = %v, want the broken link %q", err, chain)
			}
		})
	}
	if got := platform.DefaultTimeouts().EvalLiveRunDeadline; got != 320*time.Minute {
		t.Fatalf("EvalLiveRunDeadline = %v, want 5h20m", got)
	}
}

// TestValidate_SessionCreateRepoAccessDeadlineOutlastsOneQuestion pins
// SessionCreateRepoAccessDeadline's chain link: the shipped value is 45s,
// and a deadline that does not outlast one RepoAccessCheckTimeout question
// by MinTimeoutMargin is refused, naming both fields.
func TestValidate_SessionCreateRepoAccessDeadlineOutlastsOneQuestion(t *testing.T) {
	t.Parallel()

	if got := platform.DefaultTimeouts().SessionCreateRepoAccessDeadline; got != 45*time.Second {
		t.Fatalf("SessionCreateRepoAccessDeadline = %v, want 45s", got)
	}
	for _, tc := range []struct {
		name     string
		deadline func(platform.Timeouts) time.Duration
		wantErr  bool
	}{
		{name: "shipped", deadline: func(to platform.Timeouts) time.Duration { return to.SessionCreateRepoAccessDeadline }},
		{name: "equal to one question", deadline: func(to platform.Timeouts) time.Duration { return to.RepoAccessCheckTimeout }, wantErr: true},
		{name: "shorter than one question", deadline: func(to platform.Timeouts) time.Duration { return to.RepoAccessCheckTimeout / 2 }, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			to.SessionCreateRepoAccessDeadline = tc.deadline(to)
			err := to.Validate()
			var inv *platform.TimeoutInvariantError
			gotErr := errors.As(err, &inv) && inv.GreaterField == "SessionCreateRepoAccessDeadline" && inv.LesserField == "RepoAccessCheckTimeout"
			if gotErr != tc.wantErr {
				t.Fatalf("Validate() = %v, want the SessionCreateRepoAccessDeadline > RepoAccessCheckTimeout invariant error: %v", err, tc.wantErr)
			}
		})
	}
}

// TestValidate_EvalLiveStopDrain pins how long a stopped live-run case
// waits for its turn to end (technical plan §21.5): positive, at least
// MinTimeoutMargin under TurnDeadline, and 30 seconds by default.
func TestValidate_EvalLiveStopDrain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		edit      func(*platform.Timeouts)
		wantChain string
		wantField string
	}{
		{name: "the default", edit: func(*platform.Timeouts) {}},
		{name: "exactly the margin under TurnDeadline", edit: func(to *platform.Timeouts) {
			to.EvalLiveStopDrain = to.TurnDeadline - platform.MinTimeoutMargin
		}},
		{name: "equal to TurnDeadline", edit: func(to *platform.Timeouts) { to.EvalLiveStopDrain = to.TurnDeadline }, wantChain: "TurnDeadline > EvalLiveStopDrain"},
		{name: "zero", edit: func(to *platform.Timeouts) { to.EvalLiveStopDrain = 0 }, wantField: "EvalLiveStopDrain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			to := platform.DefaultTimeouts()
			tc.edit(&to)
			err := to.Validate()
			switch {
			case tc.wantChain != "":
				var inv *platform.TimeoutInvariantError
				if !errors.As(err, &inv) || inv.Chain != tc.wantChain {
					t.Fatalf("Validate() = %v, want the broken link %q", err, tc.wantChain)
				}
			case tc.wantField != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantField) {
					t.Fatalf("Validate() = %v, want a refusal naming %s", err, tc.wantField)
				}
			case err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
	if got := platform.DefaultTimeouts().EvalLiveStopDrain; got != 30*time.Second {
		t.Fatalf("EvalLiveStopDrain = %v, want 30s", got)
	}
}
