package platformswitch

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/internal/domain/integrations"
	"github.com/narvidev/narvi/internal/domain/mcpclient"
	domain "github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/platform"
)

// fakeSource answers a fixed read, and counts the reads made.
type fakeSource struct {
	names []string
	err   error
	reads int
}

func (f *fakeSource) PlatformSwitchOffs(context.Context) ([]string, error) {
	f.reads++
	return f.names, f.err
}

func newTestReader(t *testing.T, src *fakeSource) *Reader {
	t.Helper()
	r, err := newReader(src)
	if err != nil {
		t.Fatalf("newReader: %v", err)
	}
	return r
}

// TestReader_On pins On's fold: a switch the environment has off answers
// false with no read; otherwise the read decides, and a read that fails is
// off.
func TestReader_On(t *testing.T) {
	for _, tc := range []struct {
		name       string
		src        fakeSource
		s          domain.Switch
		configured bool
		want       bool
		wantReads  int
	}{
		{name: "configured off: no read", src: fakeSource{}, s: domain.IngressSlack, configured: false, want: false, wantReads: 0},
		{name: "configured, nothing off", src: fakeSource{}, s: domain.IngressSlack, configured: true, want: true, wantReads: 1},
		{name: "configured, turned off", src: fakeSource{names: []string{"ingress_slack"}}, s: domain.IngressSlack, configured: true, want: false, wantReads: 1},
		{name: "configured, another switch off", src: fakeSource{names: []string{"mcp"}}, s: domain.IngressSlack, configured: true, want: true, wantReads: 1},
		{name: "configured, implied off", src: fakeSource{names: []string{"outbound_github"}}, s: domain.IngressGitHub, configured: true, want: false, wantReads: 1},
		{name: "configured, unreadable", src: fakeSource{err: errors.New("relation does not exist")}, s: domain.IngressSlack, configured: true, want: false, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.src
			r := newTestReader(t, &src)
			if got := r.On(context.Background(), tc.s, tc.configured, domain.SiteWebhook); got != tc.want {
				t.Fatalf("On = %v, want %v", got, tc.want)
			}
			if src.reads != tc.wantReads {
				t.Fatalf("reads = %d, want %d", src.reads, tc.wantReads)
			}
		})
	}
}

// TestReader_On_ReadsEveryCall pins that nothing is cached: a clear is seen
// on the very next call.
func TestReader_On_ReadsEveryCall(t *testing.T) {
	src := &fakeSource{names: []string{"mcp"}}
	r := newTestReader(t, src)
	if r.On(context.Background(), domain.MCP, true, domain.SiteMCPGate) {
		t.Fatal("On while turned off = true")
	}
	src.names = nil
	if !r.On(context.Background(), domain.MCP, true, domain.SiteMCPGate) {
		t.Fatal("On after the clear = false: a stale read was kept")
	}
}

func TestReader_MCPMechanisms(t *testing.T) {
	both := mcpclient.Mechanisms{MetadataDocuments: true, DynamicRegistration: true}
	for _, tc := range []struct {
		name      string
		src       fakeSource
		env       mcpclient.Mechanisms
		want      mcpclient.Mechanisms
		wantReads int
	}{
		{name: "both off in the environment: no read", env: mcpclient.Mechanisms{}, want: mcpclient.Mechanisms{}, wantReads: 0},
		{name: "nothing off", env: both, want: both, wantReads: 1},
		{name: "metadata documents off", src: fakeSource{names: []string{"mcp_cimd"}}, env: both, want: mcpclient.Mechanisms{DynamicRegistration: true}, wantReads: 1},
		{name: "dynamic registration off", src: fakeSource{names: []string{"mcp_dcr"}}, env: both, want: mcpclient.Mechanisms{MetadataDocuments: true}, wantReads: 1},
		{name: "never on beyond the environment", src: fakeSource{}, env: mcpclient.Mechanisms{MetadataDocuments: true}, want: mcpclient.Mechanisms{MetadataDocuments: true}, wantReads: 1},
		{name: "unreadable clears both", src: fakeSource{err: errors.New("boom")}, env: both, want: mcpclient.Mechanisms{}, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.src
			r := newTestReader(t, &src)
			got, read := r.MCPMechanisms(context.Background(), tc.env)
			if got != tc.want || read != (tc.src.err == nil) {
				t.Fatalf("MCPMechanisms = (%+v, read %v), want (%+v, read %v)", got, read, tc.want, tc.src.err == nil)
			}
			if src.reads != tc.wantReads {
				t.Fatalf("reads = %d, want %d", src.reads, tc.wantReads)
			}
		})
	}
}

func TestReader_GitHubOutbound(t *testing.T) {
	boot := platform.MustNewGitHubOutboundConfig("gh-fake-bot-token")
	for _, tc := range []struct {
		name string
		src  fakeSource
		boot *platform.GitHubOutboundConfig
		want *platform.GitHubOutboundConfig
	}{
		{name: "off in the environment", boot: nil, want: nil},
		{name: "on", boot: boot, want: boot},
		{name: "off at runtime", src: fakeSource{names: []string{"outbound_github"}}, boot: boot, want: nil},
		{name: "ingress off leaves outbound on", src: fakeSource{names: []string{"ingress_github"}}, boot: boot, want: boot},
		{name: "unreadable", src: fakeSource{err: errors.New("boom")}, boot: boot, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.src
			r := newTestReader(t, &src)
			if got := r.GitHubOutbound(context.Background(), tc.boot, domain.SiteOutbox); got != tc.want {
				t.Fatalf("GitHubOutbound = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConfigured(t *testing.T) {
	cfg := &platform.Config{
		IngressEnabled: map[integrations.Provider]bool{integrations.ProviderSlack: true, integrations.ProviderGitHub: true},
		GitHubOutbound: platform.MustNewGitHubOutboundConfig("gh-fake-bot-token"),
		MCPEnabled:     true,
		MCPCIMDEnabled: true,
	}
	want := map[domain.Switch]bool{
		domain.IngressSlack: true, domain.IngressLinear: false, domain.IngressGitHub: true,
		domain.OutboundGitHub: true, domain.MCP: true, domain.MCPCIMD: true, domain.MCPDCR: false,
	}
	got := Configured(cfg)
	if len(got) != len(domain.All()) {
		t.Fatalf("Configured names %d switches, want every one of %d", len(got), len(domain.All()))
	}
	for s, w := range want {
		if got[s] != w {
			t.Errorf("Configured[%s] = %v, want %v", s, got[s], w)
		}
	}
}

// refusedCounts reads platform_switch_refused_total, keyed
// "switch site reason".
func refusedCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect: %v", err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "platform_switch_refused_total" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				get := func(k string) string { v, _ := dp.Attributes.Value(attribute.Key(k)); return v.AsString() }
				out[get("switch")+" "+get("site")+" "+get("reason")] += dp.Value
			}
		}
	}
	return out
}

// TestReader_RefusalCounting pins what platform_switch_refused_total
// counts: a refusal of a request, once. Narrowing the mechanisms counts
// nothing -- the request's client may be pre-registered and accepted --
// and RefuseClient counts one refusal per call, under the switch of the
// client's kind, nothing for a kind no switch gates; On counts its own
// refusals, and nothing for a switch the environment has off.
func TestReader_RefusalCounting(t *testing.T) {
	metrics := sdkmetric.NewManualReader()
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics)))
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	ctx := context.Background()
	src := &fakeSource{names: []string{"mcp_cimd", "ingress_slack"}}
	r := newTestReader(t, src)
	env := mcpclient.Mechanisms{MetadataDocuments: true, DynamicRegistration: true}
	for i := 0; i < 3; i++ {
		r.MCPMechanisms(ctx, env)
	}
	if got := refusedCounts(t, metrics); len(got) != 0 {
		t.Fatalf("counts after narrowing alone = %v, want none", got)
	}
	r.RefuseClient(ctx, mcpclient.KindMetadataDocument, true, domain.SiteMCPAuthorization)
	r.RefuseClient(ctx, mcpclient.KindDynamic, false, domain.SiteMCPBearer)
	r.RefuseClient(ctx, mcpclient.KindPreregistered, true, domain.SiteMCPBearer)
	r.On(ctx, domain.IngressSlack, true, domain.SiteWebhook)
	r.On(ctx, domain.IngressSlack, false, domain.SiteWebhook)
	r.On(ctx, domain.IngressLinear, true, domain.SiteWebhook)
	want := map[string]int64{
		"mcp_cimd mcp_authorization off": 1,
		"mcp_dcr mcp_bearer unreadable":  1,
		"ingress_slack webhook off":      1,
	}
	got := refusedCounts(t, metrics)
	if len(got) != len(want) {
		t.Fatalf("counts = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("count[%s] = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
}
