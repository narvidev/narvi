package reviewcheck

import (
	"strings"
	"testing"
)

func TestComputeOutputWithReason(t *testing.T) {
	phases := []Phase{PhaseQueued, PhaseRunning, PhaseStale, PhaseTerminalAssessed, PhaseTerminalNotAssessed, Phase("bogus")}
	reasons := []NotAssessedReason{"", NotAssessedPersonalLinkOnly, NotAssessedRolloutNotEnrolled, NotAssessedSubstrateUnsupported, NotAssessedPromptNotDelivered, NotAssessedRepoEntitlementRevoked, NotAssessedReviewCheckoutUnsupported, NotAssessedReviewCheckoutFailed, NotAssessedRuntimeCapability, NotAssessedRuntimeModel, NotAssessedNoVerdict, NotAssessedSpendCap, NotAssessedNoProgress, NotAssessedRelayCeiling, NotAssessedReason("a_reason_this_binary_does_not_know")}
	for _, p := range phases {
		for _, r := range reasons {
			t.Run(string(p)+"/"+string(r), func(t *testing.T) {
				base := ComputeOutput(p)
				got := ComputeOutputWithReason(p, r)
				if got.Status != base.Status || got.Conclusion != base.Conclusion || got.Title != base.Title {
					t.Errorf("status/conclusion/title = %q/%q/%q, want ComputeOutput's %q/%q/%q", got.Status, got.Conclusion, got.Title, base.Status, base.Conclusion, base.Title)
				}
				if !strings.HasPrefix(got.Summary, base.Summary) {
					t.Errorf("summary = %q, want it to begin with ComputeOutput's %q", got.Summary, base.Summary)
				}
				extended := got.Summary != base.Summary
				named := r == NotAssessedPersonalLinkOnly || r == NotAssessedRolloutNotEnrolled || r == NotAssessedSubstrateUnsupported || r == NotAssessedPromptNotDelivered || r == NotAssessedRepoEntitlementRevoked ||
					r == NotAssessedReviewCheckoutUnsupported || r == NotAssessedReviewCheckoutFailed || r == NotAssessedRuntimeCapability || r == NotAssessedRuntimeModel ||
					r == NotAssessedNoVerdict || r == NotAssessedSpendCap || r == NotAssessedNoProgress || r == NotAssessedRelayCeiling
				wantExtended := p == PhaseTerminalNotAssessed && named
				if extended != wantExtended {
					t.Errorf("summary extended = %v, want %v (summary %q)", extended, wantExtended, got.Summary)
				}
			})
		}
	}
}

func TestComputeOutputWithReason_PersonalLinkOnlyNamesTheCause(t *testing.T) {
	got := ComputeOutputWithReason(PhaseTerminalNotAssessed, NotAssessedPersonalLinkOnly)
	for _, want := range []string{"person's own provider link", "never runs on one", "deployment credential"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary = %q, want it to contain %q", got.Summary, want)
		}
	}
}

// TestComputeOutputWithReason_SpawnRefusalsNameTheCauseAndTheRemedy pins
// the sentences the control plane's own refusals and failed deliveries add
// to the check: what stopped the review, and what can be done.
func TestComputeOutputWithReason_SpawnRefusalsNameTheCauseAndTheRemedy(t *testing.T) {
	for _, tc := range []struct {
		reason NotAssessedReason
		want   []string
	}{
		{NotAssessedRolloutNotEnrolled, []string{"not enrolled", "enroll the repository", "request the review again"}},
		{NotAssessedSubstrateUnsupported, []string{"cannot give this session's environment", "change the provider or the environment", "request the review again"}},
		{NotAssessedPromptNotDelivered, []string{"could not be delivered", "did not run", "Requesting the review again"}},
	} {
		got := ComputeOutputWithReason(PhaseTerminalNotAssessed, tc.reason)
		for _, want := range tc.want {
			if !strings.Contains(got.Summary, want) {
				t.Errorf("%s: summary = %q, want it to contain %q", tc.reason, got.Summary, want)
			}
		}
	}
}

// TestReasonExplanation_RepoEntitlementRevoked pins the sentence a review
// check closed by an administrator's revocation adds (technical plan
// §31.4): who stopped the review, and what lifts it. It never reads as an
// installation or configuration problem.
func TestReasonExplanation_RepoEntitlementRevoked(t *testing.T) {
	got := ComputeOutputWithReason(PhaseTerminalNotAssessed, NotAssessedRepoEntitlementRevoked)
	for _, want := range []string{"An administrator of this deployment revoked new work on its repository", "the review was not run", "An administrator can restore the repository, then request the review again."} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary = %q, want it to contain %q", got.Summary, want)
		}
	}
	for _, banned := range []string{"installed", "configured", "access"} {
		if strings.Contains(strings.ToLower(got.Summary), banned) {
			t.Errorf("summary = %q, must not say %q", got.Summary, banned)
		}
	}
}

// TestReasonExplanation_ReviewCheckout pins the sentences a review check
// closed at its checkout adds (technical plan §21.1): that the review was
// not run on another tree, and what lifts it -- a rebuilt image for an
// agent too old to check out, a new request otherwise.
func TestReasonExplanation_ReviewCheckout(t *testing.T) {
	for _, tc := range []struct {
		reason NotAssessedReason
		want   []string
	}{
		{NotAssessedReviewCheckoutUnsupported, []string{"agent too old to check out the commit", "not run on another tree", "Rebuild the sandbox image", "request the review again"}},
		{NotAssessedReviewCheckoutFailed, []string{"did not check out the commit", "not run on another tree", "requesting the review again"}},
	} {
		got := ComputeOutputWithReason(PhaseTerminalNotAssessed, tc.reason)
		for _, want := range tc.want {
			if !strings.Contains(got.Summary, want) {
				t.Errorf("%s: summary = %q, want it to contain %q", tc.reason, got.Summary, want)
			}
		}
	}
}

// TestReasonExplanation_RuntimeCapability pins the sentence a review check
// closed by the dispatch refusal of a capability its session's runtime does
// not declare adds (technical plan §45.2): that the review was not run with
// fewer guarantees, where the capability is named, and what lifts it.
func TestReasonExplanation_RuntimeCapability(t *testing.T) {
	got := ComputeOutputWithReason(PhaseTerminalNotAssessed, NotAssessedRuntimeCapability)
	for _, want := range []string{"agent runtime that does not declare a capability a review needs", "not run with fewer guarantees", "The session names the capability", "default runtime to one that declares it"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary = %q, want it to contain %q", got.Summary, want)
		}
	}
	if NotAssessedRuntimeCapability != "runtime_capability" {
		t.Errorf("NotAssessedRuntimeCapability = %q, want runtime_capability", NotAssessedRuntimeCapability)
	}
}

// TestReasonExplanation_RuntimeModel pins the sentence a review check
// closed by the dispatch refusal of a model its session's runtime cannot
// run adds (technical plan §45.3): that the review was not run on another
// model, where the model and the runtime are named, and what lifts it --
// another model or another credential, never another runtime.
func TestReasonExplanation_RuntimeModel(t *testing.T) {
	got := ComputeOutputWithReason(PhaseTerminalNotAssessed, NotAssessedRuntimeModel)
	for _, want := range []string{"agent runtime that cannot run the review's model", "not run on another model in its place", "The session names the model and the runtime", "choose a model the runtime runs", "credential it accepts"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary = %q, want it to contain %q", got.Summary, want)
		}
	}
	if NotAssessedRuntimeModel != "runtime_model" || NotAssessedRuntimeModel == NotAssessedRuntimeCapability {
		t.Errorf("NotAssessedRuntimeModel = %q, want runtime_model, a reason of its own", NotAssessedRuntimeModel)
	}
}

// TestReasonExplanation_RelayCeiling pins the sentence a review check adds
// when the review's model calls reached the relay's bound on one attempt
// (technical plan §45.5): what stopped it, and that a new request has a limit
// of its own. It never reads as the session's cap, which it is not.
func TestReasonExplanation_RelayCeiling(t *testing.T) {
	if NotAssessedRelayCeiling != "relay_ceiling" {
		t.Errorf("NotAssessedRelayCeiling = %q, want relay_ceiling", NotAssessedRelayCeiling)
	}
	got := ComputeOutputWithReason(PhaseTerminalNotAssessed, NotAssessedRelayCeiling)
	for _, want := range []string{"stopped before its verdict", "the most one review attempt may make or spend", "starts a new attempt, with its own limit"} {
		if !strings.Contains(got.Summary, want) {
			t.Errorf("summary = %q, want it to contain %q", got.Summary, want)
		}
	}
	if strings.Contains(got.Summary, "spend cap") {
		t.Errorf("summary = %q, must not say %q", got.Summary, "spend cap")
	}
}

// TestReasonExplanation_SessionGuard pins the sentences a review check adds
// when the follow-up that would have asked for its verdict was ended by the
// session guard (technical plan §36.2): each names its own reason and its
// own remedy -- a raise of the cap, or a person's request, which resumes a
// session that ran its budget of work with no observable progress (§40.3's
// amendment) -- and each is the guard's reason's own name.
func TestReasonExplanation_SessionGuard(t *testing.T) {
	for _, tc := range []struct {
		reason NotAssessedReason
		name   string
		want   []string
		absent []string
	}{
		{NotAssessedSpendCap, "spend_cap", []string{"reached its spend cap", "An administrator can raise the cap"}, []string{"no observable progress"}},
		{NotAssessedNoProgress, "no_progress", []string{"run its budget of work with no observable progress", "Requesting the review again resumes it"}, []string{"spend cap", "administrator"}},
	} {
		if string(tc.reason) != tc.name {
			t.Errorf("reason = %q, want %q, the guard's own name", tc.reason, tc.name)
		}
		got := ComputeOutputWithReason(PhaseTerminalNotAssessed, tc.reason)
		for _, want := range tc.want {
			if !strings.Contains(got.Summary, want) {
				t.Errorf("%s: summary = %q, want it to contain %q", tc.reason, got.Summary, want)
			}
		}
		for _, a := range tc.absent {
			if strings.Contains(got.Summary, a) {
				t.Errorf("%s: summary = %q, must not say %q", tc.reason, got.Summary, a)
			}
		}
	}
}
