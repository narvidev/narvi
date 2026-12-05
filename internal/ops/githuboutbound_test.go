package ops

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestGitHubOutboundGuard is the backstop behind §12.5's outbound axis,
// run against this repository's real tree: the bot token's variable is
// read nowhere but internal/platform, GitHubOutboundConfig is never built
// or held by value outside it, its constructors have no production caller
// but platform.Load, and the composition root never unwraps the token.
func TestGitHubOutboundGuard(t *testing.T) {
	violations, err := ScanGitHubOutbound(repoRoot(t))
	if err != nil {
		t.Fatalf("ScanGitHubOutbound: %v", err)
	}
	if len(violations) > 0 {
		lines := make([]string, len(violations))
		for i, v := range violations {
			lines[i] = v.String()
		}
		t.Errorf("%d GitHub outbound violation(s) -- the bot credential reaches consumers only as *platform.GitHubOutboundConfig, built by platform.Load (technical plan §12.5):\n\t%s",
			len(violations), strings.Join(lines, "\n\t"))
	}
}

// TestGitHubOutboundSites is rule d against this repository's real tree:
// every file that unwraps the bot token is classified, and each worker
// tick and request-time bot call reads GitHub outbound's runtime off
// (technical plan §40.2's amendment) where its entry says.
func TestGitHubOutboundSites(t *testing.T) {
	violations, err := ScanGitHubOutboundSites(repoRoot(t))
	if err != nil {
		t.Fatalf("ScanGitHubOutboundSites: %v", err)
	}
	for _, v := range violations {
		t.Error(v.String())
	}
}

// TestScanGitHubOutboundSites_RuleD proves rule d fires on each shape it
// exists for, and stays quiet on the classified ones, over a synthetic
// tree and registry per case.
func TestScanGitHubOutboundSites_RuleD(t *testing.T) {
	const (
		tick = "package w\nfunc (w *W) PumpOnce() { if !w.s.On(ctx, platformswitch.OutboundGitHub, true, site) { return }; w.process() }\nfunc (w *W) process() { _ = w.o.BotToken() }\n"
		read = "package h\nfunc H() { o := platformswitch.GitHubOutbound(ctx, s, boot, site); _ = o.BotToken() }\n"
	)
	tests := []struct {
		name    string
		path    string
		src     string
		sites   []GitHubOutboundSite
		details []string // a fragment of each violation expected, in order
	}{
		{"unclassified file", "internal/foo/foo.go", "package foo\nfunc f() { _ = c.BotToken() }\n", nil,
			[]string{"does not classify"}},
		{"a test file is out of scope", "internal/foo/foo_test.go", "package foo\nfunc f() { _ = c.BotToken() }\n", nil, nil},
		{"the composition root is rule c's", "controlplane/x.go", "package controlplane\nfunc f() { _ = c.BotToken() }\n", nil, nil},
		{"held lane", "internal/n/n.go", "package n\nfunc (n *N) Notify() { _ = n.o.BotToken() }\n",
			[]GitHubOutboundSite{{File: "internal/n/n.go", Class: SiteHeldLane}}, nil},
		{"stale entry", "internal/n/n.go", "package n\nfunc f() {}\n",
			[]GitHubOutboundSite{{File: "internal/n/n.go", Class: SiteHeldLane}}, []string{"calls no .BotToken()"}},
		{"unknown class", "internal/n/n.go", "package n\nfunc f() { _ = c.BotToken() }\n",
			[]GitHubOutboundSite{{File: "internal/n/n.go", Class: "outbox"}}, []string{"unknown class"}},
		{"worker tick reads the switch", "internal/w/w.go", tick,
			[]GitHubOutboundSite{{File: "internal/w/w.go", Class: SiteWorkerTick, ReadIn: "PumpOnce", Reached: []string{"process"}}}, nil},
		{"worker tick without the read", "internal/w/w.go", "package w\nfunc (w *W) PumpOnce() { w.process() }\nfunc (w *W) process() { _ = w.o.BotToken() }\n",
			[]GitHubOutboundSite{{File: "internal/w/w.go", Class: SiteWorkerTick, ReadIn: "PumpOnce", Reached: []string{"process"}}}, []string{"does not read GitHub outbound"}},
		{"worker tick reading another switch", "internal/w/w.go", strings.Replace(tick, "OutboundGitHub", "IngressGitHub", 1),
			[]GitHubOutboundSite{{File: "internal/w/w.go", Class: SiteWorkerTick, ReadIn: "PumpOnce", Reached: []string{"process"}}}, []string{"does not read GitHub outbound"}},
		{"bot call outside ReadIn and Reached", "internal/w/w.go", tick,
			[]GitHubOutboundSite{{File: "internal/w/w.go", Class: SiteWorkerTick, ReadIn: "PumpOnce"}}, []string{"neither ReadIn"}},
		{"request-time site reads the switch", "internal/h/h.go", read,
			[]GitHubOutboundSite{{File: "internal/h/h.go", Class: SiteReadsSwitch, ReadIn: "H"}}, nil},
		{"request-time site without the read", "internal/h/h.go", "package h\nfunc H() { _ = boot.BotToken() }\n",
			[]GitHubOutboundSite{{File: "internal/h/h.go", Class: SiteReadsSwitch, ReadIn: "H"}}, []string{"does not call GitHubOutbound("}},
		{"ReadIn missing", "internal/h/h.go", read,
			[]GitHubOutboundSite{{File: "internal/h/h.go", Class: SiteReadsSwitch, ReadIn: "Gone"}}, []string{"not a function of the file", "neither ReadIn"}},
		{"classified twice", "internal/n/n.go", "package n\nfunc f() { _ = c.BotToken() }\n",
			[]GitHubOutboundSite{{File: "internal/n/n.go", Class: SiteHeldLane}, {File: "internal/n/n.go", Class: SiteIngress}}, []string{"classified twice"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.src), 0o600); err != nil {
				t.Fatal(err)
			}

			violations, err := scanGitHubOutboundSites(root, tc.sites)
			if err != nil {
				t.Fatalf("scanGitHubOutboundSites: %v", err)
			}
			if len(violations) != len(tc.details) {
				t.Fatalf("violations = %v, want %d", violations, len(tc.details))
			}
			for i, v := range violations {
				if v.Rule != "d" || !strings.Contains(v.Detail, tc.details[i]) {
					t.Errorf("violation %d = %v, want rule d containing %q", i, v, tc.details[i])
				}
			}
		})
	}
}

// TestScanGitHubOutbound_Rules proves each rule fires on the shape it
// exists for, and stays quiet on the shapes it allows, over a synthetic
// tree per case.
func TestScanGitHubOutbound_Rules(t *testing.T) {
	const imp = `import "github.com/narvidev/narvi/internal/platform"` + "\n"
	tests := []struct {
		name  string
		path  string
		src   string
		rules []string // the rules expected to fire, in order
	}{
		{"a: variable read outside platform", "internal/foo/foo.go",
			"package foo\nimport \"os\"\nvar _ = os.Getenv(\"NARVI_GITHUB_BOT_TOKEN\")\n", []string{"a"}},
		{"a: a test may set it to drive Load", "internal/foo/foo_test.go",
			"package foo\nimport \"os\"\nfunc f() { _ = os.Setenv(\"NARVI_GITHUB_BOT_TOKEN\", \"x\") }\n", nil},
		{"a: a comment naming it is not a read", "internal/foo/foo.go",
			"package foo\n// NARVI_GITHUB_BOT_TOKEN is read by platform.Load.\nvar x = 1\n", nil},
		{"a: platform itself reads it", "internal/platform/x.go",
			"package platform\nconst n = \"NARVI_GITHUB_BOT_TOKEN\"\n", nil},
		{"b: composite literal", "internal/foo/foo.go",
			"package foo\n" + imp + "var _ = platform.GitHubOutboundConfig{}\n", []string{"b"}},
		{"b: address of a composite literal", "internal/foo/foo_test.go",
			"package foo\n" + imp + "var _ = &platform.GitHubOutboundConfig{}\n", []string{"b"}},
		{"b: new()", "internal/foo/foo.go",
			"package foo\n" + imp + "var _ = new(platform.GitHubOutboundConfig)\n", []string{"b"}},
		{"b: a value variable", "internal/foo/foo.go",
			"package foo\n" + imp + "var v platform.GitHubOutboundConfig\n", []string{"b"}},
		{"b: under another import name", "internal/foo/foo.go",
			"package foo\nimport p \"github.com/narvidev/narvi/internal/platform\"\nvar _ = p.GitHubOutboundConfig{}\n", []string{"b"}},
		{"b: behind a pointer is the one allowed shape", "internal/foo/foo.go",
			"package foo\n" + imp + "func f(c *platform.GitHubOutboundConfig) []*platform.GitHubOutboundConfig { return nil }\n", nil},
		{"b: constructor called from production code", "internal/foo/foo.go",
			"package foo\n" + imp + "var _, _ = platform.NewGitHubOutboundConfig(\"x\")\n", []string{"b"}},
		{"b: test constructor called from production code", "controlplane/x.go",
			"package controlplane\n" + imp + "var _ = platform.MustNewGitHubOutboundConfig(\"x\")\n", []string{"b"}},
		{"b: constructors are fine in tests", "internal/foo/foo_test.go",
			"package foo\n" + imp + "var _ = platform.MustNewGitHubOutboundConfig(\"x\")\n", nil},
		{"c: composition root unwraps the token", "controlplane/x.go",
			"package controlplane\n" + imp + "func f(c *platform.Config) string { return c.GitHubOutbound.BotToken() }\n", []string{"c"}},
		{"c: a controlplane test may", "controlplane/x_test.go",
			"package controlplane\n" + imp + "func f(c *platform.Config) string { return c.GitHubOutbound.BotToken() }\n", nil},
		{"c: a consumer unwraps inside itself", "internal/foo/foo.go",
			"package foo\n" + imp + "func f(c *platform.GitHubOutboundConfig) string { return c.BotToken() }\n", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.src), 0o600); err != nil {
				t.Fatal(err)
			}

			violations, err := ScanGitHubOutbound(root)
			if err != nil {
				t.Fatalf("ScanGitHubOutbound: %v", err)
			}
			var got []string
			for _, v := range violations {
				got = append(got, v.Rule)
			}
			if !slices.Equal(got, tc.rules) {
				t.Errorf("rules fired = %v, want %v (violations: %v)", got, tc.rules, violations)
			}
		})
	}
}
