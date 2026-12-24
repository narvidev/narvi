package sessionactor

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/platformswitch"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	domainplatformswitch "github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/platform"
)

// tripwireCodeHost fails the test on any GitHub call it receives -- the
// stand-in for a code host an actor must NOT reach while GitHub outbound
// is off (§12.5). It satisfies reviewcontext.Fetcher explicitly, and
// ports.SourceControl through the embedded nil interface: any port
// method it does not override panics, which fails the test just as
// loudly.
type tripwireCodeHost struct {
	ports.SourceControl
	t     *testing.T
	calls int
}

func (h *tripwireCodeHost) GetPullRequest(context.Context, string, string, int32, string) (githubapi.PullRequest, error) {
	h.calls++
	h.t.Error("GetPullRequest called with GitHub outbound off")
	return githubapi.PullRequest{}, nil
}

func (h *tripwireCodeHost) GetCompareDiff(context.Context, string, string, string, string, string) (string, bool, error) {
	h.calls++
	h.t.Error("GetCompareDiff called with GitHub outbound off")
	return "", false, nil
}

func (h *tripwireCodeHost) ResolveBranchSHA(context.Context, ports.ResolveBranchSHASpec) (string, string, error) {
	h.calls++
	h.t.Error("ResolveBranchSHA called with GitHub outbound off")
	return "", "", nil
}

func (h *tripwireCodeHost) GetTextFile(context.Context, string, string, string, string, string, int) (githubapi.TextFile, bool, error) {
	h.calls++
	h.t.Error("GetTextFile called with GitHub outbound off")
	return githubapi.TextFile{}, false, nil
}

func (h *tripwireCodeHost) CreatePR(context.Context, ports.CreatePRSpec) (ports.PRRef, error) {
	h.calls++
	h.t.Error("CreatePR called with GitHub outbound off")
	return ports.PRRef{}, nil
}

// offSwitch is a platformswitch.GitHubOutboundSwitch reading GitHub
// outbound off at runtime (technical plan §40.2's amendment): it answers
// nil, and records each site it was read at.
type offSwitch struct{ sites []domainplatformswitch.Site }

func (s *offSwitch) GitHubOutbound(_ context.Context, _ *platform.GitHubOutboundConfig, site domainplatformswitch.Site) *platform.GitHubOutboundConfig {
	s.sites = append(s.sites, site)
	return nil
}

// outboundOffCase is one way GitHub outbound is off for an actor: in the
// environment (no config), or at runtime (a config, and a switch reading
// it off).
type outboundOffCase struct {
	name     string
	outbound *platform.GitHubOutboundConfig
	switches *offSwitch
}

func outboundOffCases() []outboundOffCase {
	return []outboundOffCase{
		{name: "off in the environment"},
		{name: "off at runtime", outbound: platform.MustNewGitHubOutboundConfig("bot-tok"), switches: &offSwitch{}},
	}
}

// actorSwitch is tc's switch as the actor holds it: a nil interface, not
// a nil *offSwitch, when the case has none.
func (tc outboundOffCase) actorSwitch() platformswitch.GitHubOutboundSwitch {
	if tc.switches == nil {
		return nil
	}
	return tc.switches
}

// assertReadAt checks the runtime case read the switch once, at want.
func (tc outboundOffCase) assertReadAt(t *testing.T, want domainplatformswitch.Site) {
	t.Helper()
	if tc.switches != nil && !reflect.DeepEqual(tc.switches.sites, []domainplatformswitch.Site{want}) {
		t.Errorf("switch read at %v, want once at %s", tc.switches.sites, want)
	}
}

// TestFetchAutoRetriggerReviewContext_OutboundOff_NoCall proves the
// actor's automatic re-review takes its existing degraded path -- an
// empty review.PreFetchedContext that says no read was made
// (review.InputReadNotFetched, §26.3) -- when GitHub outbound is off, in
// the environment or at runtime, WITHOUT calling the code host: a
// configured diff fetcher is not enough to read a pull request as the bot.
func TestFetchAutoRetriggerReviewContext_OutboundOff_NoCall(t *testing.T) {
	for _, tc := range outboundOffCases() {
		t.Run(tc.name, func(t *testing.T) {
			host := &tripwireCodeHost{t: t}
			a := &Actor{
				reviewDiffFetcher:    host,
				githubOutbound:       tc.outbound,
				githubOutboundSwitch: tc.actorSwitch(),
				logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
			}

			got := a.fetchAutoRetriggerReviewContext(context.Background(), "acme/widgets", 7)

			if want := (reviewattempt.PullRequest{Context: review.PreFetchedContext{InputRead: review.InputReadNotFetched}}); !reflect.DeepEqual(got, want) {
				t.Errorf("fetchAutoRetriggerReviewContext() = %+v, want %+v", got, want)
			}
			if host.calls != 0 {
				t.Errorf("code host called %d times, want 0", host.calls)
			}
			tc.assertReadAt(t, domainplatformswitch.SiteAutoReReview)
		})
	}
}

// TestCreateSentinelFixPRBestEffort_OutboundOff_NoCall proves the actor
// skips the sentinel fix PR when GitHub outbound is off, in the
// environment or at runtime, before any read or call: the actor here has
// no stores at all, so reaching the sentinel_fixes read would panic, and
// the tripwire code host fails the test on a CreatePR.
func TestCreateSentinelFixPRBestEffort_OutboundOff_NoCall(t *testing.T) {
	for _, tc := range outboundOffCases() {
		t.Run(tc.name, func(t *testing.T) {
			host := &tripwireCodeHost{t: t}
			a := &Actor{
				sourceControl:        host,
				githubOutbound:       tc.outbound,
				githubOutboundSwitch: tc.actorSwitch(),
				logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
			}

			a.createSentinelFixPRBestEffort(context.Background(), sandboxws.PushComplete{}, false)

			if host.calls != 0 {
				t.Errorf("code host called %d times, want 0", host.calls)
			}
			tc.assertReadAt(t, domainplatformswitch.SiteSentinelFixPR)
		})
	}
}

// TestCompareReviewContext_OutboundOff_Unconfirmed proves a queued review
// attempt's context check reads unconfirmed, for want of the bot, when
// GitHub outbound is off, in the environment or at runtime, before any
// read: the actor has no stores, and the code host panics on GetOpenPR.
func TestCompareReviewContext_OutboundOff_Unconfirmed(t *testing.T) {
	head := "sha-head"
	row := sqlcgen.GetReviewAttemptToCheckRow{ReviewHeadSha: &head, ReviewVerdictContext: []byte(`{}`)}
	for _, tc := range outboundOffCases() {
		t.Run(tc.name, func(t *testing.T) {
			host := &tripwireCodeHost{t: t}
			a := &Actor{
				reviewLiveReader:     host,
				githubOutbound:       tc.outbound,
				githubOutboundSwitch: tc.actorSwitch(),
				logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
			}

			outcome, reason, liveHead := a.compareReviewContext(context.Background(), row)

			if outcome != reviewContextUnconfirmed || reason != reviewContextReasonNoToken || liveHead != "" {
				t.Errorf("compareReviewContext() = (%v, %q, %q), want unconfirmed for want of the bot", outcome, reason, liveHead)
			}
			if host.calls != 0 {
				t.Errorf("code host called %d times, want 0", host.calls)
			}
			tc.assertReadAt(t, domainplatformswitch.SiteReviewContextCheck)
		})
	}
}
