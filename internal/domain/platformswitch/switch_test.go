package platformswitch

import (
	"slices"
	"testing"
)

// TestEffective is every combination of configured x turned off x implied
// x read, for a switch with an implying switch (GitHub ingress) and one
// without (Slack ingress): on only when configured, read, not turned off
// and not implied off.
func TestEffective(t *testing.T) {
	for _, s := range []Switch{IngressGitHub, IngressSlack} {
		for _, configured := range []bool{false, true} {
			for _, off := range []bool{false, true} {
				for _, implied := range []bool{false, true} {
					for _, read := range []bool{false, true} {
						offs := Offs{}
						if off {
							offs[s] = true
						}
						if implied {
							offs[OutboundGitHub] = true
						}
						impliedOff := implied && s == IngressGitHub
						want := configured && read && !off && !impliedOff
						if got := Effective(s, configured, offs, read); got != want {
							t.Errorf("Effective(%s, configured %v, off %v, outbound off %v, read %v) = %v, want %v",
								s, configured, off, implied, read, got, want)
						}
					}
				}
			}
		}
	}
}

// TestEffective_UnreadNeverOn pins the rule for a read that failed: no
// runtime state, however empty, turns a switch on when nothing was read.
func TestEffective_UnreadNeverOn(t *testing.T) {
	for _, s := range All() {
		for _, offs := range []Offs{nil, {}, {MCP: true}} {
			if Effective(s, true, offs, false) {
				t.Errorf("Effective(%s, configured, %v, unread) = true, want off", s, offs)
			}
		}
	}
}

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		name string
		want Switch
		ok   bool
	}{
		{"ingress_slack", IngressSlack, true},
		{"ingress_linear", IngressLinear, true},
		{"ingress_github", IngressGitHub, true},
		{"outbound_github", OutboundGitHub, true},
		{"mcp", MCP, true},
		{"mcp_cimd", MCPCIMD, true},
		{"mcp_dcr", MCPDCR, true},
		{"Ingress_Slack", "", false},
		{"MCP", "", false},
		{"ingress_slack ", "", false},
		{"outbound_slack", "", false},
		{"", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Parse(tc.name)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Parse(%q) = (%q, %v), want (%q, %v)", tc.name, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestWritable pins which switches an administrator may change at
// runtime: every switch but GitHub outbound, which waits for its bot-call
// sites.
func TestWritable(t *testing.T) {
	for _, s := range All() {
		if want := s != OutboundGitHub; Writable(s) != want {
			t.Errorf("Writable(%s) = %v, want %v", s, Writable(s), want)
		}
	}
	if Writable("ingress_unknown") {
		t.Error("an unknown switch is writable")
	}
}

func TestImplication(t *testing.T) {
	if got := Implies(OutboundGitHub); !slices.Equal(got, []Switch{IngressGitHub}) {
		t.Errorf("Implies(outbound_github) = %v, want [ingress_github]", got)
	}
	if got := ImpliedBy(IngressGitHub); !slices.Equal(got, []Switch{OutboundGitHub}) {
		t.Errorf("ImpliedBy(ingress_github) = %v, want [outbound_github]", got)
	}
	for _, s := range All() {
		if s == IngressGitHub {
			continue
		}
		if got := ImpliedBy(s); len(got) != 0 {
			t.Errorf("ImpliedBy(%s) = %v, want none", s, got)
		}
	}
	if by, ok := ImpliedOffBy(IngressGitHub, Offs{OutboundGitHub: true}); !ok || by != OutboundGitHub {
		t.Errorf("ImpliedOffBy(ingress_github, outbound off) = (%q, %v), want outbound_github", by, ok)
	}
	if _, ok := ImpliedOffBy(IngressGitHub, Offs{IngressGitHub: true}); ok {
		t.Error("ImpliedOffBy(ingress_github, only itself off) reports an implying switch")
	}
}

func TestOffsOf(t *testing.T) {
	got := OffsOf([]string{"mcp", "ingress_slack", "a_newer_binarys_switch"})
	if len(got) != 2 || !got[MCP] || !got[IngressSlack] {
		t.Fatalf("OffsOf = %v, want mcp and ingress_slack only", got)
	}
}

func TestAll(t *testing.T) {
	got := All()
	want := []Switch{IngressSlack, IngressLinear, IngressGitHub, OutboundGitHub, MCP, MCPCIMD, MCPDCR}
	if !slices.Equal(got, want) {
		t.Fatalf("All() = %v, want %v", got, want)
	}
	got[0] = "mutated"
	if All()[0] != IngressSlack {
		t.Fatal("All() shares its backing array")
	}
}
