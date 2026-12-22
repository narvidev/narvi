package ops

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/guard"
)

// TestScanGuardRegistry_RepoTree is the build-time half of technical plan
// §33.6, run against this repository's real tree: every guard the domain
// declares is registered, every floor and criterion is produced in a
// registered function, every caller that evaluates guards is a registered
// host or reader, every switch site still counts, and every guard has its
// refusal test.
func TestScanGuardRegistry_RepoTree(t *testing.T) {
	violations, err := ScanGuardRegistry(repoRoot(t))
	if err != nil {
		t.Fatalf("ScanGuardRegistry: %v", err)
	}
	if len(violations) > 0 {
		lines := make([]string, len(violations))
		for i, v := range violations {
			lines[i] = v.String()
		}
		t.Errorf("%d guard registry violation(s) -- every guard is registered, produced where registered and counted where it is evaluated (technical plan §33.6):\n\t%s",
			len(violations), strings.Join(lines, "\n\t"))
	}
}

// TestGuardTables_EachEntrySaysWhy keeps the tables honest: every entry
// names a file that exists, says why, and is listed once.
func TestGuardTables_EachEntrySaysWhy(t *testing.T) {
	root := repoRoot(t)
	exists := func(what, file string) {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	seen := map[string]bool{}
	once := func(key string) {
		if seen[key] {
			t.Errorf("%s is listed twice", key)
		}
		seen[key] = true
	}
	for _, p := range GuardProducers {
		exists(p.Function, p.File)
		once("producer " + p.File + "|" + p.Function + "|" + p.Type)
		if len(strings.Fields(p.Reason)) < 6 {
			t.Errorf("%s|%s: reason %q does not say why", p.File, p.Function, p.Reason)
		}
	}
	for _, s := range GuardCallSites {
		exists(s.Function, s.File)
		once("site " + s.File + "|" + s.Function + "|" + s.Callee)
		if s.Calls < 1 || len(strings.Fields(s.Reason)) < 6 {
			t.Errorf("%s|%s: %d calls, reason %q", s.File, s.Function, s.Calls, s.Reason)
		}
	}
	for _, s := range GuardSwitchSites {
		exists(s.Function, s.File)
		once("switch " + s.File + "|" + s.Function + "|" + s.Call)
		if s.Calls < 1 || len(strings.Fields(s.Reason)) < 6 {
			t.Errorf("%s|%s: %d calls, reason %q", s.File, s.Function, s.Calls, s.Reason)
		}
	}
	for _, rt := range GuardRefusalTests {
		exists(string(rt.Guard), rt.File)
		if !strings.HasSuffix(rt.File, "_test.go") {
			t.Errorf("%s's refusal test %s is not a test file", rt.Guard, rt.File)
		}
	}
	if len(GuardRefusalTests) != len(guard.Registry()) {
		t.Errorf("%d refusal tests for %d guards", len(GuardRefusalTests), len(guard.Registry()))
	}
}

// The fixture tree ScanGuardRegistry's rules are checked against: one
// floor, two criteria, one session bound, both operator switches and one
// platform switch, a host for each counted host, a composer and a reader.
const (
	gfReview      = "internal/domain/review/shippable.go"
	gfAutoapprove = "internal/domain/autoapproval/assess.go"
	gfSession     = "internal/domain/sessionguard/guard.go"
	gfAutonomy    = "internal/domain/autonomy/site.go"
	gfReviewpost  = "internal/domain/reviewpost/validate.go"
	gfGuard       = "internal/domain/guard/registry.go"
	gfGuardTest   = "internal/domain/guard/outcomes_test.go"
	gfPost        = "internal/app/verdicts/post.go"
	gfRevalidate  = "internal/app/merge/revalidate.go"
	gfAdmit       = "internal/app/turns/admit.go"
	gfInbox       = "internal/app/inbox/read.go"
	gfRollout     = "internal/app/rollout/gate.go"
	gfRolloutTest = "internal/app/rollout/gate_test.go"
	gfFreezeTest  = "internal/app/freeze/freeze_test.go"
	gfMetrics     = "internal/app/metrics/metrics.go"
	gfPlatformSw  = "internal/domain/platformswitch/switch.go"
	gfSwitchGate  = "internal/app/gates/mcp.go"
	gfSwitchTest  = "internal/app/gates/mcp_test.go"
)

var guardFixture = map[string]string{
	gfReview: `package review

type ShippableInput string

const (
	ShippableInputRiskLevel ShippableInput = "risk_level"
	ShippableInputPremise   ShippableInput = "premise"
)

type Blocker struct{ Input ShippableInput }

type floor struct{ input ShippableInput }

func ComputeShippable() []Blocker {
	return assess([]floor{{input: ShippableInputRiskLevel}, floor{input: ShippableInputPremise}})
}

func assess(fs []floor) []Blocker {
	var out []Blocker
	for _, f := range fs {
		out = append(out, Blocker{Input: f.input})
	}
	return out
}
`,
	gfAutoapprove: `package autoapproval

type Criterion string

const (
	CriterionDraft Criterion = "draft"
	CriterionCI    Criterion = "ci"
)

type UnmetCriterion struct{ Criterion Criterion }

func AssessMerge(draft bool) []UnmetCriterion { return assessPath(draft) }

func assessPath(draft bool) []UnmetCriterion {
	if draft {
		return []UnmetCriterion{{Criterion: CriterionDraft}}
	}
	return nil
}

func ComputeEligible() bool { return len(AssessMerge(false)) == 0 }
`,
	gfSession: `package sessionguard

type Reason string

const ReasonSpendCap Reason = "spend_cap"

func Decide() *Reason { return nil }
`,
	gfAutonomy: `package autonomy

type SkipReason string

const SkipFrozen SkipReason = "frozen"
`,
	gfReviewpost: `package reviewpost

import "github.com/narvidev/narvi/internal/domain/review"

func BuildVerdict() []review.Blocker { return review.ComputeShippable() }
`,
	gfGuard: `package guard

type Key string

const (
	FloorPremise         Key = "floor.premise"
	CriterionDraft       Key = "criterion.draft"
	CriterionCI          Key = "criterion.ci"
	SessionSpendCap      Key = "session.spend_cap"
	SwitchAutonomyFreeze Key = "switch.autonomy_freeze"
	SwitchRolloutCohort  Key = "switch.rollout_cohort"
	SwitchMCP            Key = "switch.mcp"
)
`,
	gfGuardTest: `package guard_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/guard"
)

func TestFloors(t *testing.T) { _ = guard.FloorPremise }

func TestCriteria(t *testing.T) { _, _ = guard.CriterionDraft, guard.CriterionCI }

func TestBounds(t *testing.T) { _ = guard.SessionSpendCap }
`,
	gfPost: `package verdicts

import "github.com/narvidev/narvi/internal/domain/reviewpost"

type recorder interface{ Record() }

func Post(deps struct{ GuardCount recorder }) {
	_ = reviewpost.BuildVerdict()
}
`,
	gfRevalidate: `package merge

import "github.com/narvidev/narvi/internal/domain/autoapproval"

func revalidate() bool {
	return len(autoapproval.AssessMerge(true)) == 0
}
`,
	gfAdmit: `package turns

import "github.com/narvidev/narvi/internal/domain/sessionguard"

func admit() bool { return sessionguard.Decide() == nil }
`,
	gfInbox: `package inbox

import "github.com/narvidev/narvi/internal/domain/autoapproval"

func show() int { return len(autoapproval.AssessMerge(false)) }
`,
	gfRollout: `package rollout

func gate(refused bool) {
	if refused {
		recordRolloutRefusal()
	}
}

func recordRolloutRefusal() {}
`,
	gfRolloutTest: `package rollout

import "testing"

func TestGateRefuses(t *testing.T) { gate(true) }
`,
	gfFreezeTest: `package freeze

import "testing"

func TestFrozen(t *testing.T) {}
`,
	gfMetrics: `package metrics

func register(m meter) {
	_, _ = m.Int64Counter("autonomy_freeze_skip_total")
	_, _ = m.Int64Counter("session_guard_refused_total")
	_, _ = m.Int64Counter("session_rollout_refused_total")
	_, _ = m.Int64Counter("platform_switch_refused_total")
}
`,
	gfPlatformSw: `package platformswitch

type Switch string

const MCP Switch = "mcp"
`,
	gfSwitchGate: `package gates

type reader interface{ On() bool }

func mcpGate(r reader) bool { return r.On() }
`,
	gfSwitchTest: `package gates

import "testing"

func TestMCPGateRefuses(t *testing.T) {}
`,
}

func guardFixtureTables() guardScanTables {
	caseGuard := func(key guard.Key, family guard.Family, source string) guard.Guard {
		return guard.Guard{Key: key, Family: family, Source: source, Counting: guard.CountingCase, Readout: guard.ReadoutAlert}
	}
	spendCap := caseGuard(guard.SessionSpendCap, guard.FamilySessionBound, "spend_cap")
	spendCap.EventCounter = "session_guard_refused_total"
	return guardScanTables{
		registry: []guard.Guard{
			caseGuard(guard.FloorPremise, guard.FamilyFloor, "premise"),
			caseGuard(guard.CriterionDraft, guard.FamilyCriterion, "draft"),
			caseGuard(guard.CriterionCI, guard.FamilyCriterion, "ci"),
			spendCap,
			{Key: guard.SwitchAutonomyFreeze, Family: guard.FamilySwitch, Reasons: []guard.Reason{"frozen"}, EventCounter: "autonomy_freeze_skip_total", Counting: guard.CountingEvent},
			{Key: guard.SwitchRolloutCohort, Family: guard.FamilySwitch, Reasons: []guard.Reason{"not_enrolled"}, EventCounter: "session_rollout_refused_total", Counting: guard.CountingEvent},
			{Key: guard.SwitchMCP, Family: guard.FamilySwitch, Source: "mcp", Reasons: []guard.Reason{"off", "unreadable"}, EventCounter: "platform_switch_refused_total", Counting: guard.CountingEvent},
		},
		producers: []GuardProducer{
			{File: gfReview, Function: "ComputeShippable", Type: guardTypeFloor, Reason: "fixture"},
			{File: gfReview, Function: "assess", Type: guardTypeBlocker, Reason: "fixture"},
			{File: gfAutoapprove, Function: "assessPath", Type: guardTypeCriterion, Reason: "fixture"},
		},
		sites: []GuardCallSite{
			{File: gfPost, Function: "Post", Callee: guardCalleeBuildVerdict, Calls: 1, Role: GuardRoleHost, Hosts: []guard.Host{guard.HostVerdictPosted}, Reason: "the fixture's verdict endpoint host"},
			{File: gfRevalidate, Function: "revalidate", Callee: guardCalleeAssessMerge, Calls: 1, Role: GuardRoleHost, Hosts: []guard.Host{guard.HostMergeClick, guard.HostAutoMergeTick}, Reason: "the fixture's merge re-validation host"},
			{File: gfAdmit, Function: "admit", Callee: guardCalleeDecide, Calls: 1, Role: GuardRoleHost, Hosts: []guard.Host{guard.HostTurnAdmitted}, Reason: "the fixture's turn admission host here"},
			{File: gfReviewpost, Function: "BuildVerdict", Callee: guardCalleeComputeShippable, Calls: 1, Role: GuardRoleComposer, Reason: "the fixture's composition of a verdict class"},
			{File: gfInbox, Function: "show", Callee: guardCalleeAssessMerge, Calls: 1, Role: GuardRoleReader, Reason: "the fixture's inbox shows and refuses nothing"},
		},
		switches: []GuardSwitchSite{
			{Guards: []guard.Key{guard.SwitchRolloutCohort}, File: gfRollout, Function: "gate", Call: "recordRolloutRefusal", Calls: 1, Reason: "fixture"},
			{Guards: []guard.Key{guard.SwitchMCP}, File: gfSwitchGate, Function: "mcpGate", Call: "On", Calls: 1, Reason: "fixture"},
		},
		tests: []GuardRefusalTest{
			{Guard: guard.FloorPremise, File: gfGuardTest, Function: "TestFloors"},
			{Guard: guard.CriterionDraft, File: gfGuardTest, Function: "TestCriteria"},
			{Guard: guard.CriterionCI, File: gfGuardTest, Function: "TestCriteria"},
			{Guard: guard.SessionSpendCap, File: gfGuardTest, Function: "TestBounds"},
			{Guard: guard.SwitchAutonomyFreeze, File: gfFreezeTest, Function: "TestFrozen"},
			{Guard: guard.SwitchRolloutCohort, File: gfRolloutTest, Function: "TestGateRefuses"},
			{Guard: guard.SwitchMCP, File: gfSwitchTest, Function: "TestMCPGateRefuses"},
		},
	}
}

// TestScanGuardRegistry_Rules checks each rule against the fixture tree:
// the tree as written is clean, and each edit fires the rule it breaks,
// naming what broke it.
func TestScanGuardRegistry_Rules(t *testing.T) {
	replace := func(files map[string]string, file, old, with string) {
		if !strings.Contains(files[file], old) {
			t.Fatalf("fixture edit: %s does not contain %q", file, old)
		}
		files[file] = strings.Replace(files[file], old, with, 1)
	}
	for _, tc := range []struct {
		name   string
		edit   func(files map[string]string, tb *guardScanTables)
		rules  []string // the rules expected to fire, sorted
		detail string   // a word every violation's detail must carry
	}{
		{name: "the fixture tree as written", edit: func(map[string]string, *guardScanTables) {}},
		{
			name: "a floor the domain declares with no entry",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfReview, `ShippableInputPremise   ShippableInput = "premise"`, `ShippableInputPremise   ShippableInput = "premise"
	ShippableInputNew       ShippableInput = "new_floor"`)
			},
			rules: []string{"a"}, detail: "ShippableInputNew",
		},
		{
			name: "a criterion renamed under its entry",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfAutoapprove, `CriterionCI    Criterion = "ci"`, `CriterionCI    Criterion = "ci_green"`)
			},
			rules: []string{"a", "a"}, detail: "ci",
		},
		{
			name: "a session bound the domain declares with no entry",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfSession, `const ReasonSpendCap Reason = "spend_cap"`, "const ReasonSpendCap Reason = \"spend_cap\"\n\nconst ReasonIdle Reason = \"idle\"")
			},
			rules: []string{"a"}, detail: "ReasonIdle",
		},
		{
			name: "a freeze reason the registry does not list",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfAutonomy, `const SkipFrozen SkipReason = "frozen"`, "const (\n\tSkipFrozen SkipReason = \"frozen\"\n\tSkipLate SkipReason = \"late\"\n)")
			},
			rules: []string{"a"}, detail: "SkipLate",
		},
		{
			name: "an event counter no production file registers",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfMetrics, `	_, _ = m.Int64Counter("session_guard_refused_total")
`, "")
			},
			rules: []string{"a"}, detail: "session_guard_refused_total",
		},
		{
			name: "a floor built outside its producers",
			edit: func(f map[string]string, _ *guardScanTables) {
				f[gfReview] += "\nfunc sneak() floor { return floor{input: ShippableInputPremise} }\n"
			},
			rules: []string{"b"}, detail: "sneak",
		},
		{
			name: "an unmet criterion built in an app package",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfRevalidate, "\treturn len(", "\t_ = autoapproval.UnmetCriterion{Criterion: \"x\"}\n\treturn len(")
			},
			rules: []string{"b"}, detail: "revalidate",
		},
		{
			name: "an unmet criterion whose type its slice elides",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfRevalidate, "\treturn len(", "\t_ = []*autoapproval.UnmetCriterion{{Criterion: \"x\"}}\n\treturn len(")
			},
			rules: []string{"b"}, detail: "revalidate",
		},
		{
			name: "a blocker built in a package-level variable",
			edit: func(f map[string]string, _ *guardScanTables) {
				f[gfInbox] += "\nvar sample = []review.Blocker{{Input: \"premise\"}}\n"
				replace(f, gfInbox, `import "github.com/narvidev/narvi/internal/domain/autoapproval"`, "import (\n\t\"github.com/narvidev/narvi/internal/domain/autoapproval\"\n\t\"github.com/narvidev/narvi/internal/domain/review\"\n)")
			},
			rules: []string{"b"}, detail: "package-level",
		},
		{
			name: "a registered producer that builds none",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfAutoapprove, "return []UnmetCriterion{{Criterion: CriterionDraft}}", "return nil")
			},
			rules: []string{"b"}, detail: "builds none",
		},
		{
			name: "a new caller of AssessMerge",
			edit: func(f map[string]string, _ *guardScanTables) {
				f["internal/app/report/report.go"] = "package report\n\nimport ap \"github.com/narvidev/narvi/internal/domain/autoapproval\"\n\nfunc report() { _ = ap.AssessMerge(false) }\n"
			},
			rules: []string{"c"}, detail: "report",
		},
		{
			name: "a host that calls its callee twice",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfRevalidate, "\treturn len(", "\t_ = autoapproval.AssessMerge(false)\n\treturn len(")
			},
			rules: []string{"c"}, detail: "2 time(s)",
		},
		{
			name: "a host that no longer calls its callee",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfAdmit, "return sessionguard.Decide() == nil", "return true")
				replace(f, gfAdmit, `import "github.com/narvidev/narvi/internal/domain/sessionguard"`, "")
			},
			rules: []string{"c"}, detail: "0 time(s)",
		},
		{
			name: "a production call of ComputeEligible",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfInbox, "return len(autoapproval.AssessMerge(false))", "_ = autoapproval.ComputeEligible()\n\treturn len(autoapproval.AssessMerge(false))")
			},
			rules: []string{"c"}, detail: "ComputeEligible",
		},
		{
			name: "a host that records a case it is not registered to",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfPost, "\t_ = reviewpost.BuildVerdict()\n", "\t_ = reviewpost.BuildVerdict()\n\tdeps.GuardCount.Record()\n")
			},
			rules: []string{"c"}, detail: "recorder 1 time(s)",
		},
		{
			name: "a host registered to record that records nothing",
			edit: func(_ map[string]string, tb *guardScanTables) {
				tb.sites = slices.Clone(tb.sites)
				tb.sites[0].Records = 1
			},
			rules: []string{"c"}, detail: "recorder 0 time(s)",
		},
		{
			name: "a counted host with no site",
			edit: func(_ map[string]string, tb *guardScanTables) {
				tb.sites = slices.Clone(tb.sites)
				tb.sites[1].Hosts = []guard.Host{guard.HostMergeClick}
			},
			rules: []string{"c"}, detail: "auto_merge_tick",
		},
		{
			name: "a switch site that no longer counts",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfRollout, "\tif refused {\n\t\trecordRolloutRefusal()\n\t}\n", "")
			},
			rules: []string{"d"}, detail: "0 time(s)",
		},
		{
			name: "a switch counted where no site is registered",
			edit: func(f map[string]string, _ *guardScanTables) {
				f[gfRollout] += "\nfunc spawn() { recordRolloutRefusal() }\n"
			},
			rules: []string{"d"}, detail: "spawn",
		},
		{
			name:  "a switch with no site and no other scan",
			edit:  func(_ map[string]string, tb *guardScanTables) { tb.switches = tb.switches[1:] },
			rules: []string{"d"}, detail: "rollout",
		},
		{
			name: "a platform switch the domain declares with no entry",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfPlatformSw, `const MCP Switch = "mcp"`, "const (\n\tMCP Switch = \"mcp\"\n\tMCPDCR Switch = \"mcp_dcr\"\n)")
			},
			rules: []string{"a"}, detail: "MCPDCR",
		},
		{
			name: "a platform switch entry the domain no longer declares",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfPlatformSw, `const MCP Switch = "mcp"`, `const MCP Switch = "mcp_surface"`)
			},
			rules: []string{"a", "a"}, detail: "mcp",
		},
		{
			name: "a platform switch read where no site is registered",
			edit: func(f map[string]string, _ *guardScanTables) {
				f[gfSwitchGate] += "\nfunc cimdGate(r reader) bool { return r.On() }\n"
			},
			rules: []string{"d"}, detail: "cimdGate",
		},
		{
			name: "a platform switch site that no longer reads it",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfSwitchGate, "return r.On()", "return true")
			},
			rules: []string{"d"}, detail: "0 time(s)",
		},
		{
			name: "a site naming no switch",
			edit: func(_ map[string]string, tb *guardScanTables) {
				tb.switches = slices.Clone(tb.switches)
				tb.switches[1].Guards = nil
			},
			rules: []string{"d", "d"}, detail: "",
		},
		{
			name: "a site naming a switch the registry does not hold",
			edit: func(_ map[string]string, tb *guardScanTables) {
				tb.switches = slices.Clone(tb.switches)
				tb.switches[1].Guards = []guard.Key{guard.SwitchMCP, "switch.teams"}
			},
			rules: []string{"d"}, detail: "switch.teams",
		},
		{
			name: "a refusal test renamed away",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfRolloutTest, "func TestGateRefuses(", "func TestGateRefusesLater(")
			},
			rules: []string{"e"}, detail: "TestGateRefuses",
		},
		{
			name: "a case guard's test that does not drive it",
			edit: func(f map[string]string, _ *guardScanTables) {
				replace(f, gfGuardTest, "func TestBounds(t *testing.T) { _ = guard.SessionSpendCap }", "func TestBounds(t *testing.T) {}")
			},
			rules: []string{"e"}, detail: "SessionSpendCap",
		},
		{
			name:  "a guard with no refusal test",
			edit:  func(_ map[string]string, tb *guardScanTables) { tb.tests = tb.tests[1:] },
			rules: []string{"e"}, detail: "floor.premise",
		},
		{
			name: "test files and testdata are not production",
			edit: func(f map[string]string, _ *guardScanTables) {
				f["internal/app/merge/revalidate_test.go"] = "package merge\n\nimport \"github.com/narvidev/narvi/internal/domain/autoapproval\"\n\nvar _ = autoapproval.UnmetCriterion{}\n\nfunc helper() { _ = autoapproval.AssessMerge(false); _ = autoapproval.ComputeEligible() }\n"
				f["internal/app/merge/testdata/fake.go"] = "package fake\n\nimport \"github.com/narvidev/narvi/internal/domain/autoapproval\"\n\nfunc fake() { _ = autoapproval.AssessMerge(false) }\n"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{}
			for k, v := range guardFixture {
				files[k] = v
			}
			tables := guardFixtureTables()
			tc.edit(files, &tables)
			root := t.TempDir()
			for rel, src := range files {
				path := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			violations, err := scanGuardRegistry(root, tables)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			var rules []string
			for _, v := range violations {
				rules = append(rules, v.Rule)
				if tc.detail != "" && !strings.Contains(v.Detail, tc.detail) && !strings.Contains(v.File, tc.detail) {
					t.Errorf("violation %s does not name %q", v, tc.detail)
				}
			}
			slices.Sort(rules)
			if !slices.Equal(rules, tc.rules) {
				t.Fatalf("rules fired = %v, want %v:\n%v", rules, tc.rules, violations)
			}
		})
	}
}
