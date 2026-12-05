package platformswitch

import (
	"context"
	"errors"
	"testing"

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
			if got := r.MCPMechanisms(context.Background(), tc.env, domain.SiteMCPBearer); got != tc.want {
				t.Fatalf("MCPMechanisms = %+v, want %+v", got, tc.want)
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
