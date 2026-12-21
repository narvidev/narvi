package ops

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/narvidev/narvi/internal/domain/guard"
)

// This file is the build-time half of technical plan §33.6: the registry
// in internal/domain/guard names every guard, and ScanGuardRegistry fails
// the build when the code and the registry part ways -- a floor, a
// criterion or a session bound the domain declares with no entry, a floor
// or a criterion produced outside the functions registered to produce it,
// a guard evaluated by a caller that is neither a registered host nor a
// registered reader, a switch's call site that stops counting, a guard
// with no refusal test. Like ScanAutonomyFreezeSites it is a name-based
// check on syntax.

// The packages ScanGuardRegistry reads by name.
const (
	guardDomainImportPath        = "github.com/narvidev/narvi/internal/domain/guard"
	reviewDomainImportPath       = "github.com/narvidev/narvi/internal/domain/review"
	reviewpostDomainImportPath   = "github.com/narvidev/narvi/internal/domain/reviewpost"
	autoapprovalDomainImportPath = "github.com/narvidev/narvi/internal/domain/autoapproval"
	sessionguardDomainImportPath = "github.com/narvidev/narvi/internal/domain/sessionguard"

	guardDomainDir        = "internal/domain/guard"
	reviewDomainDir       = "internal/domain/review"
	reviewpostDomainDir   = "internal/domain/reviewpost"
	autoapprovalDomainDir = "internal/domain/autoapproval"
	sessionguardDomainDir = "internal/domain/sessionguard"

	platformswitchDomainDir = "internal/domain/platformswitch"
)

// The types whose literals produce a floor or a criterion, as
// GuardProducer.Type names them.
const (
	guardTypeFloor     = "review.floor"
	guardTypeBlocker   = "review.Blocker"
	guardTypeCriterion = "autoapproval.UnmetCriterion"
)

// The callees that evaluate guards, as GuardCallSite.Callee names them.
const (
	guardCalleeBuildVerdict     = "reviewpost.BuildVerdict"
	guardCalleeComputeShippable = "review.ComputeShippable"
	guardCalleeAssessMerge      = "autoapproval.AssessMerge"
	guardCalleeDecide           = "sessionguard.Decide"
)

// guardCallees maps an evaluating callee to its package and name;
// guardForbiddenCallees are the ones no production code calls, since they
// evaluate criteria with no host to count them.
var (
	guardCallees = map[string]struct{ dir, importPath, name string }{
		guardCalleeBuildVerdict:     {reviewpostDomainDir, reviewpostDomainImportPath, "BuildVerdict"},
		guardCalleeComputeShippable: {reviewDomainDir, reviewDomainImportPath, "ComputeShippable"},
		guardCalleeAssessMerge:      {autoapprovalDomainDir, autoapprovalDomainImportPath, "AssessMerge"},
		guardCalleeDecide:           {sessionguardDomainDir, sessionguardDomainImportPath, "Decide"},
	}
	guardForbiddenCallees = map[string]bool{"ComputeEligible": true, "ComputeEligibleWithAcceptance": true}

	// guardRecorderMethods and guardRecorderHolders are how a host's call
	// of the case recorder is recognized: a Record or RecordAndCount
	// method on a value held under the name guardCount or GuardCount.
	guardRecorderMethods = map[string]bool{"Record": true, "RecordAndCount": true}
	guardRecorderHolders = map[string]bool{"guardCount": true, "GuardCount": true}
)

// The roles of a GuardCallSite.
const (
	// GuardRoleHost evaluates guards for one of guard.CountedHosts.
	GuardRoleHost = "host"
	// GuardRoleComposer is a domain function a host calls, which itself
	// calls an evaluating callee: counted where its hosts call it.
	GuardRoleComposer = "composer"
	// GuardRoleReader evaluates guards to show or replay them and refuses
	// no action.
	GuardRoleReader = "reader"
)

// GuardProducer is one function registered to build a floor's or a
// criterion's literal.
type GuardProducer struct {
	File     string
	Function string
	Type     string // guardTypeFloor, guardTypeBlocker or guardTypeCriterion
	Reason   string
}

// GuardProducers is rule (b)'s list: the only functions that build a
// floor, a blocker or an unmet criterion.
var GuardProducers = []GuardProducer{
	{File: "internal/domain/review/shippable.go", Function: "ComputeShippable", Type: guardTypeFloor, Reason: "composes the risk baseline and every floor, one floor value per input"},
	{File: "internal/domain/review/shippable.go", Function: "assess", Type: guardTypeBlocker, Reason: "turns every floor above auto into the blocker that names it"},
	{File: "internal/domain/review/openfindings.go", Function: "openFindingsFloor", Type: guardTypeFloor, Reason: "the open findings' floor, from the stored count"},
	{File: "internal/domain/review/openfindings.go", Function: "couldNotReadFloor", Type: guardTypeFloor, Reason: "the could-not-read findings' floor, from the same count"},
	{File: "internal/domain/review/openfindings.go", Function: "contestedPointsFloor", Type: guardTypeFloor, Reason: "the contested points' floor, from the digest"},
	{File: "internal/domain/autoapproval/assess.go", Function: "exclusion", Type: guardTypeCriterion, Reason: "lists the exclusion that holds, alone"},
	{File: "internal/domain/autoapproval/assess.go", Function: "assessPath", Type: guardTypeCriterion, Reason: "lists the path conditions the merge paths apply around the engine"},
	{File: "internal/domain/autoapproval/assess.go", Function: "assessEngine", Type: guardTypeCriterion, Reason: "lists the engine's criteria, in ComputeEligible's order"},
	{File: "internal/app/reviewverdict/convert.go", Function: "readoutHeaderFromRow", Type: guardTypeBlocker, Reason: "rebuilds a stored verdict's blockers from its row: it reads a blocker back and produces none"},
}

// GuardCallSite is one production function that calls an evaluating
// callee.
type GuardCallSite struct {
	File     string
	Function string
	Callee   string // guardCalleeBuildVerdict, ...
	// Calls is how many times Function calls Callee.
	Calls int
	Role  string
	// Hosts are the counted hosts a host site evaluates for.
	Hosts []guard.Host
	// Records is how many times a host site calls the case recorder.
	Records int
	Reason  string
}

// GuardCallSites is rule (c)'s list: every production caller of a callee
// that evaluates guards, outside the callee's own package.
var GuardCallSites = []GuardCallSite{
	{
		File: "internal/adapters/inbound/httpapi/reviewverdict.go", Function: "PostReviewVerdict", Callee: guardCalleeBuildVerdict, Calls: 1,
		Role: GuardRoleHost, Hosts: []guard.Host{guard.HostVerdictPosted}, Records: 1,
		Reason: "the verdict endpoint computes the class once, in the transaction that stores the verdict, and records its floors after the commit",
	},
	{
		File: "internal/app/decisioninbox/revalidate.go", Function: "revalidateCore", Callee: guardCalleeAssessMerge, Calls: 2,
		Role: GuardRoleHost, Hosts: []guard.Host{guard.HostMergeClick, guard.HostAutoMergeTick}, Records: 2,
		Reason: "the Merge click and the auto-merge worker's live re-validation share this core, an exclusion's assessment and the full one, each recorded under the host that ran it",
	},
	{
		File: "internal/app/turnguard/guard.go", Function: "admit", Callee: guardCalleeDecide, Calls: 1,
		Role: GuardRoleHost, Hosts: []guard.Host{guard.HostTurnAdmitted}, Records: 1,
		Reason: "the session guard decides every turn of every stage here, in the caller's transaction, and records an admission's bounds in a savepoint of it; a refusal's are recorded by Bound.record, which every refusal path reaches",
	},
	{
		File: "internal/domain/reviewpost/validate.go", Function: "BuildVerdict", Callee: guardCalleeComputeShippable, Calls: 1,
		Role:   GuardRoleComposer,
		Reason: "the one composition of a verdict's class from its input, counted where the verdict endpoint calls it",
	},
	{
		File: "internal/app/decisioninbox/aggregate.go", Function: "buildPROpenItem", Callee: guardCalleeAssessMerge, Calls: 1,
		Role:   GuardRoleReader,
		Reason: "the decision inbox shows a handoff's or a release cut's one exclusion; it refuses no action",
	},
	{
		File: "internal/app/decisioninbox/aggregate.go", Function: "assessRow", Callee: guardCalleeAssessMerge, Calls: 1,
		Role:   GuardRoleReader,
		Reason: "the decision inbox shows a row's unmet criteria from cached reads, per viewer; it refuses no action",
	},
	{
		File: "internal/evalbench/opencodelive/recorder.go", Function: "verdictResponse", Callee: guardCalleeBuildVerdict, Calls: 1,
		Role:   GuardRoleReader,
		Reason: "the bench replays a recorded verdict offline to rebuild the endpoint's response; nothing is posted",
	},
}

// GuardSwitchSite is one call site that counts a switch's refusal on its
// existing event counter.
type GuardSwitchSite struct {
	// Guards are the switches the site counts: one for the rollout
	// cohort's sites, every platform switch a gate parameterized by its
	// switch reads (the webhook gate reads three).
	Guards   []guard.Key
	File     string
	Function string
	// Call is the name of the counting function or method Function calls,
	// Calls times.
	Call   string
	Calls  int
	Reason string
}

// GuardSwitchSites is rule (d)'s list. The autonomy freeze is not in it:
// ScanAutonomyFreezeSites checks every site's read (guardSwitchesScannedElsewhere).
var GuardSwitchSites = []GuardSwitchSite{
	{
		Guards: []guard.Key{guard.SwitchRolloutCohort}, File: "internal/adapters/inbound/httpapi/rolloutgate.go", Function: "checkRolloutGate", Call: "recordRolloutRefusal", Calls: 1,
		Reason: "a session creation the cohort gate refuses is counted where it is refused",
	},
	{
		Guards: []guard.Key{guard.SwitchRolloutCohort}, File: "internal/app/sessionactor/dispatch.go", Function: "refuseIfRolloutUnenrolled", Call: "recordRolloutRefusal", Calls: 2,
		Reason: "a spawn, restore or resume the cohort gate refuses is counted on both of its refusing paths",
	},
	{
		Guards: []guard.Key{guard.SwitchRolloutCohort}, File: "internal/app/sessionactor/dispatch.go", Function: "executeDispatch", Call: "recordRolloutRefusal", Calls: 1,
		Reason: "a turn dispatch rolloutRefusalForDispatch refuses is counted where the dispatch is ended",
	},

	// The platform switches: internal/app/platformswitch.Reader counts a
	// refusal inside On, for the switch it is asked, and inside
	// RefuseClient, for a client-registration mechanism's switch, so every
	// production call of either is a counting site. The request-time GitHub
	// outbound sites call the package's GitHubOutbound, which reaches On
	// through the Reader's own GitHubOutbound (registered below);
	// GitHubOutboundSites checks each of them reads it.
	{
		Guards: []guard.Key{guard.SwitchIngressSlack, guard.SwitchIngressLinear, guard.SwitchIngressGitHub}, File: "internal/adapters/inbound/httpapi/switchgate.go", Function: "RequireSwitchOn", Call: "On", Calls: 1,
		Reason: "every ingress route's gate reads its own switch through On once per request, the composition root naming the switch",
	},
	{
		Guards: []guard.Key{guard.SwitchIngressSlack, guard.SwitchIngressLinear, guard.SwitchOutboundGitHub}, File: "internal/app/outboxworker/builder.go", Function: "attempt", Call: "On", Calls: 1,
		Reason: "each outbox delivery attempt reads the switch its kind rides on, Slack's or Linear's ingress or GitHub outbound, and holds the row while it is off",
	},
	{
		Guards: []guard.Key{guard.SwitchOutboundGitHub}, File: "internal/app/automerge/worker.go", Function: "PumpOnce", Call: "On", Calls: 1,
		Reason: "the auto-merge worker's tick reads GitHub outbound before listing any candidate",
	},
	{
		Guards: []guard.Key{guard.SwitchOutboundGitHub}, File: "internal/app/automerge/worker.go", Function: "mergeCandidate", Call: "On", Calls: 2,
		Reason: "a candidate's re-validation and its merge each read GitHub outbound again, so a switch turned off mid-tick stops the next call",
	},
	{
		Guards: []guard.Key{guard.SwitchOutboundGitHub}, File: "internal/app/releasereview/worker.go", Function: "PumpOnce", Call: "On", Calls: 2,
		Reason: "the release-manifest worker's tick reads GitHub outbound before its batch and again before each later repository",
	},
	{
		Guards: []guard.Key{guard.SwitchOutboundGitHub}, File: "internal/app/platformswitch/reader.go", Function: "GitHubOutbound", Call: "On", Calls: 1,
		Reason: "every request-time GitHub bot call reads GitHub outbound through this one method, which counts through On",
	},
	{
		Guards: []guard.Key{guard.SwitchMCP, guard.SwitchMCPDCR}, File: "controlplane/serve.go", Function: "Build", Call: "On", Calls: 1,
		Reason: "the MCP surface's route gates, the dynamic registration route's among them, read their switch through one closure the composition root builds",
	},
	{
		Guards: []guard.Key{guard.SwitchMCPCIMD, guard.SwitchMCPDCR}, File: "internal/adapters/inbound/auth/mcpbearer.go", Function: "RequireMCPBearer", Call: "RefuseClient", Calls: 1,
		Reason: "an /mcp request whose client's registration mechanism is off at runtime is refused and counted once",
	},
	{
		Guards: []guard.Key{guard.SwitchMCPCIMD, guard.SwitchMCPDCR}, File: "internal/adapters/inbound/mcpauth/server.go", Function: "clientUsable", Call: "RefuseClient", Calls: 1,
		Reason: "the authorization server refuses and counts a client whose registration mechanism is off at runtime",
	},
}

// guardSwitchesScannedElsewhere are the switches another scan checks.
var guardSwitchesScannedElsewhere = map[guard.Key]string{
	guard.SwitchAutonomyFreeze: "ScanAutonomyFreezeSites",
}

// GuardRefusalTest is the test that drives one guard to refuse through its
// caller, or, for a backstop, shows it cannot. A case-counted guard's test
// function names the guard's key constant.
type GuardRefusalTest struct {
	Guard    guard.Key
	File     string
	Function string
}

// GuardRefusalTests is rule (e)'s list, one entry per registered guard.
var GuardRefusalTests = func() []GuardRefusalTest {
	const (
		verdictFloor = "internal/adapters/inbound/httpapi/guardcount_integration_test.go"
		floors       = "TestPostReviewVerdict_EachFloorRefusesOnce"
		revalidation = "internal/app/decisioninbox/guardcount_integration_test.go"
		criteria     = "TestRevalidateForMerge_EachCriterionRefusesOnce"
		admission    = "internal/app/turnguard/guardcount_integration_test.go"
		bounds       = "TestCreateLockedTurn_EachBoundRefusesOnce"
	)
	var out []GuardRefusalTest
	for _, g := range guard.Registry() {
		switch g.Family {
		case guard.FamilyFloor:
			out = append(out, GuardRefusalTest{Guard: g.Key, File: verdictFloor, Function: floors})
		case guard.FamilyCriterion:
			out = append(out, GuardRefusalTest{Guard: g.Key, File: revalidation, Function: criteria})
		case guard.FamilySessionBound:
			out = append(out, GuardRefusalTest{Guard: g.Key, File: admission, Function: bounds})
		}
	}
	const productionRouter = "controlplane/platformswitch_integration_test.go"
	return append(out,
		GuardRefusalTest{Guard: guard.SwitchAutonomyFreeze, File: "internal/app/automerge/freeze_integration_test.go", Function: "TestAutoMerge_Frozen_NoReadNoMerge"},
		GuardRefusalTest{Guard: guard.SwitchRolloutCohort, File: "internal/app/sessionactor/dispatch_rollout_integration_test.go", Function: "TestRefuseIfRolloutUnenrolled_RecordsRolloutRefusedTotal_OnGenuineRefusal"},
		GuardRefusalTest{Guard: guard.SwitchIngressSlack, File: productionRouter, Function: "TestPlatformSwitches_ProductionRouter"},
		GuardRefusalTest{Guard: guard.SwitchIngressLinear, File: productionRouter, Function: "TestPlatformSwitches_ProductionRouter"},
		GuardRefusalTest{Guard: guard.SwitchIngressGitHub, File: productionRouter, Function: "TestPlatformSwitches_ProductionRouter"},
		GuardRefusalTest{Guard: guard.SwitchOutboundGitHub, File: "internal/app/automerge/switch_integration_test.go", Function: "TestAutoMerge_GitHubOutboundOffAtRuntime_SkipsTheTickAndKeepsTheCandidate"},
		GuardRefusalTest{Guard: guard.SwitchMCP, File: productionRouter, Function: "TestPlatformSwitches_ProductionRouter"},
		GuardRefusalTest{Guard: guard.SwitchMCPCIMD, File: "internal/adapters/inbound/mcpauth/switch_integration_test.go", Function: "TestClientMechanismOffAtRuntime_RefusedThenRestored"},
		GuardRefusalTest{Guard: guard.SwitchMCPDCR, File: productionRouter, Function: "TestPlatformSwitches_ProductionRouter"},
	)
}()

// GuardRegistryViolation is one place the source parts ways with the
// guard registry. Rule names the check that caught it:
//
//   - "a": a ShippableInput (but the risk level), a Criterion, a session
//     guard Reason or a freeze SkipReason the domain declares has no
//     registry entry, or an entry names one it does not declare; or an
//     entry's event counter is not registered by production code.
//   - "b": a floor, blocker or unmet-criterion literal outside the
//     functions GuardProducers registers, or a registered producer that
//     no longer builds one.
//   - "c": a production call of an evaluating callee outside a registered
//     site, a registered site whose calls or recorder calls changed, a
//     counted host with no site, or a production call of ComputeEligible.
//   - "d": a switch's registered call site that no longer counts, or a
//     switch with no site.
//   - "e": a guard with no refusal test, a test that is gone, or a
//     case-counted guard's test that does not name its key.
//
// What the scan cannot see: a callee reached through a function value or
// a dot import, a literal built through an alias type, a result ignored.
type GuardRegistryViolation struct {
	File   string // slash-separated, relative to the scanned root
	Line   int
	Rule   string
	Detail string
}

func (v GuardRegistryViolation) String() string {
	return fmt.Sprintf("%s:%d: rule (%s): %s", v.File, v.Line, v.Rule, v.Detail)
}

// guardScanTables is what ScanGuardRegistry checks the tree against.
type guardScanTables struct {
	registry  []guard.Guard
	producers []GuardProducer
	sites     []GuardCallSite
	switches  []GuardSwitchSite
	tests     []GuardRefusalTest
}

// ScanGuardRegistry checks the tree under root against the guard registry
// and this file's tables, and returns every GuardRegistryViolation,
// sorted.
func ScanGuardRegistry(root string) ([]GuardRegistryViolation, error) {
	return scanGuardRegistry(root, guardScanTables{
		registry:  guard.Registry(),
		producers: GuardProducers,
		sites:     GuardCallSites,
		switches:  GuardSwitchSites,
		tests:     GuardRefusalTests,
	})
}

// guardScan is one run of the scan.
type guardScan struct {
	root   string
	fset   *token.FileSet
	parsed map[string]*ast.File
	out    []GuardRegistryViolation
}

func (s *guardScan) parse(rel string) (*ast.File, error) {
	if f, ok := s.parsed[rel]; ok {
		return f, nil
	}
	f, err := parser.ParseFile(s.fset, filepath.Join(s.root, filepath.FromSlash(rel)), nil, 0)
	if err != nil {
		return nil, err
	}
	s.parsed[rel] = f
	return f, nil
}

func (s *guardScan) add(file string, pos token.Pos, rule, detail string) {
	line := 0
	if pos.IsValid() {
		line = s.fset.Position(pos).Line
	}
	s.out = append(s.out, GuardRegistryViolation{File: file, Line: line, Rule: rule, Detail: detail})
}

func scanGuardRegistry(root string, t guardScanTables) ([]GuardRegistryViolation, error) {
	s := &guardScan{root: root, fset: token.NewFileSet(), parsed: map[string]*ast.File{}}

	files, err := s.productionFiles()
	if err != nil {
		return nil, err
	}
	if err := s.ruleA(t); err != nil {
		return nil, err
	}
	s.ruleB(t, files)
	s.ruleC(t, files)
	s.ruleD(t, files)
	if err := s.ruleE(t); err != nil {
		return nil, err
	}

	sort.Slice(s.out, func(i, j int) bool {
		a, b := s.out[i], s.out[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Detail < b.Detail
	})
	return s.out, nil
}

// productionFiles parses every production .go file under root's internal,
// cmd and controlplane directories: not a _test.go file, not under a
// testdata directory. The paths are slash-separated and relative to root.
func (s *guardScan) productionFiles() ([]string, error) {
	var files []string
	for _, dir := range []string{"internal", "cmd", "controlplane"} {
		base := filepath.Join(s.root, dir)
		if _, err := os.Stat(base); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(s.root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if _, err := s.parse(rel); err != nil {
				return fmt.Errorf("ops: parse %s: %w", rel, err)
			}
			files = append(files, rel)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}

// ruleA: every guard the domain declares is registered, and every entry
// names a declared one; every event counter is a registered instrument.
func (s *guardScan) ruleA(t guardScanTables) error {
	const registryFile = guardDomainDir + "/registry.go"
	sources := map[guard.Family]map[string]guard.Key{}
	var freezeReasons map[string]guard.Key
	platformSwitches := map[string]guard.Key{}
	for _, g := range t.registry {
		if sources[g.Family] == nil {
			sources[g.Family] = map[string]guard.Key{}
		}
		if g.Family != guard.FamilySwitch {
			sources[g.Family][g.Source] = g.Key
		} else if g.Source != "" {
			platformSwitches[g.Source] = g.Key
		}
		if g.Key == guard.SwitchAutonomyFreeze {
			freezeReasons = map[string]guard.Key{}
			for _, r := range g.Reasons {
				freezeReasons[string(r)] = g.Key
			}
		}
	}

	for _, c := range []struct {
		dir, typeName, skipName, what string
		registered                    map[string]guard.Key
	}{
		{reviewDomainDir, "ShippableInput", "ShippableInputRiskLevel", "a floor", sources[guard.FamilyFloor]},
		{autoapprovalDomainDir, "Criterion", "", "a merge criterion", sources[guard.FamilyCriterion]},
		{sessionguardDomainDir, "Reason", "", "a session guard bound", sources[guard.FamilySessionBound]},
		{autonomyDomainDir, "SkipReason", "", "a reason of the autonomy freeze", freezeReasons},
		{platformswitchDomainDir, "Switch", "", "a platform switch", platformSwitches},
	} {
		declared, err := declaredStringConsts(s.root, c.dir, c.typeName)
		if err != nil {
			return err
		}
		values := map[string]bool{}
		var names []string
		for name := range declared {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if name == c.skipName {
				continue
			}
			value := declared[name]
			values[value] = true
			if _, ok := c.registered[value]; !ok {
				s.add(c.dir, token.NoPos, "a", fmt.Sprintf("%s declares %s (%s %q) with no entry in internal/domain/guard's registry -- every guard is registered with its host, reasons and refusal test (§33.6)", c.dir, name, c.what, value))
			}
		}
		var registered []string
		for value := range c.registered {
			registered = append(registered, value)
		}
		sort.Strings(registered)
		for _, value := range registered {
			if !values[value] {
				s.add(registryFile, token.NoPos, "a", fmt.Sprintf("%s names %s %q, which %s does not declare: drop the stale entry", c.registered[value], c.what, value, c.dir))
			}
		}
	}

	var roots []string
	for _, dir := range []string{"internal", "cmd", "controlplane"} {
		if _, err := os.Stat(filepath.Join(s.root, dir)); err == nil {
			roots = append(roots, filepath.Join(s.root, dir))
		}
	}
	instruments, err := ScanRegisteredInstruments(roots...)
	if err != nil {
		return err
	}
	for _, g := range t.registry {
		if g.EventCounter != "" {
			if _, ok := instruments[g.EventCounter]; !ok {
				s.add(registryFile, token.NoPos, "a", fmt.Sprintf("%s names event counter %q, which no production file registers", g.Key, g.EventCounter))
			}
		}
	}
	return nil
}

// ruleB: a floor, a blocker or an unmet criterion is built only in a
// registered producer, and every registered producer still builds one.
func (s *guardScan) ruleB(t guardScanTables, files []string) {
	allowed := map[string]bool{}
	found := map[string]bool{}
	for _, p := range t.producers {
		allowed[p.File+"|"+p.Function+"|"+p.Type] = true
	}
	for _, rel := range files {
		file := s.parsed[rel]
		imports := importNames(file)
		dir := filepath.ToSlash(filepath.Dir(rel))
		eachFunc(file, func(fn string, body ast.Node) {
			ast.Inspect(body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				typ := guardLiteralType(dir, imports, lit.Type)
				if elem := guardElementType(dir, imports, lit.Type); elem != "" {
					for _, e := range lit.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok {
							e = kv.Value
						}
						if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
							e = u.X
						}
						if inner, ok := e.(*ast.CompositeLit); ok && inner.Type == nil {
							s.checkProducer(rel, fn, elem, inner.Pos(), allowed, found)
						}
					}
				}
				if typ != "" {
					s.checkProducer(rel, fn, typ, lit.Pos(), allowed, found)
				}
				return true
			})
		})
	}
	for _, p := range t.producers {
		if !found[p.File+"|"+p.Function+"|"+p.Type] {
			s.add(p.File, token.NoPos, "b", fmt.Sprintf("%s is registered to build a %s literal and builds none: drop or move the entry", p.Function, p.Type))
		}
	}
}

func (s *guardScan) checkProducer(rel, fn, typ string, pos token.Pos, allowed, found map[string]bool) {
	key := rel + "|" + fn + "|" + typ
	if allowed[key] {
		found[key] = true
		return
	}
	where := fn
	if where == "" {
		where = "a package-level declaration"
	}
	s.add(rel, pos, "b", fmt.Sprintf("a %s literal is built in %s, which internal/ops.GuardProducers does not register -- a floor or a criterion produced outside the registry is never counted (§33.6)", typ, where))
}

// ruleC: every production call of an evaluating callee is a registered
// site; every registered site still calls it as registered; every counted
// host has a site; nothing calls ComputeEligible.
func (s *guardScan) ruleC(t guardScanTables, files []string) {
	type siteKey struct{ file, fn, callee string }
	registered := map[siteKey]GuardCallSite{}
	for _, site := range t.sites {
		registered[siteKey{site.File, site.Function, site.Callee}] = site
	}
	calls := map[siteKey]int{}
	for _, rel := range files {
		file := s.parsed[rel]
		imports := importNames(file)
		dir := filepath.ToSlash(filepath.Dir(rel))
		eachFunc(file, func(fn string, body ast.Node) {
			ast.Inspect(body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				path := imports[pkg.Name]
				if path == autoapprovalDomainImportPath && guardForbiddenCallees[sel.Sel.Name] {
					s.add(rel, call.Pos(), "c", fmt.Sprintf("%s calls autoapproval.%s, which no production code calls: eligibility is read from AssessMerge at a registered host, where its criteria are counted", fnOrPackage(fn), sel.Sel.Name))
					return true
				}
				for name, callee := range guardCallees {
					if path != callee.importPath || sel.Sel.Name != callee.name || dir == callee.dir {
						continue
					}
					k := siteKey{rel, fn, name}
					calls[k]++
					if _, ok := registered[k]; !ok {
						s.add(rel, call.Pos(), "c", fmt.Sprintf("%s calls %s and is not registered in internal/ops.GuardCallSites -- register it as a host whose guards are counted, or as a reader that refuses no action, saying why", fnOrPackage(fn), name))
					}
				}
				return true
			})
		})
	}

	counted := map[guard.Host]bool{}
	for _, h := range guard.CountedHosts() {
		counted[h] = false
	}
	for _, site := range t.sites {
		file, err := s.parse(site.File)
		if err != nil {
			s.add(site.File, token.NoPos, "c", fmt.Sprintf("%s's call of %s: cannot parse the file: %v", site.Function, site.Callee, err))
			continue
		}
		fn := findFunc(file, site.Function)
		if fn == nil {
			s.add(site.File, token.NoPos, "c", fmt.Sprintf("%s is registered to call %s, and the file no longer declares it", site.Function, site.Callee))
			continue
		}
		if n := calls[siteKey{site.File, site.Function, site.Callee}]; n != site.Calls {
			s.add(site.File, fn.Pos(), "c", fmt.Sprintf("%s calls %s %d time(s), registered %d time(s) -- update internal/ops.GuardCallSites with the calls themselves", site.Function, site.Callee, n, site.Calls))
		}
		switch site.Role {
		case GuardRoleHost:
			if len(site.Hosts) == 0 {
				s.add(site.File, fn.Pos(), "c", fmt.Sprintf("%s is a host with no host named", site.Function))
			}
			for _, h := range site.Hosts {
				if _, ok := counted[h]; !ok {
					s.add(site.File, fn.Pos(), "c", fmt.Sprintf("%s names host %q, which is not one of guard.CountedHosts", site.Function, h))
				}
				counted[h] = true
			}
			if n := countRecorderCalls(fn.Body); n != site.Records {
				s.add(site.File, fn.Pos(), "c", fmt.Sprintf("%s calls the case recorder %d time(s), registered %d time(s) -- a host that stops recording is never counted (§33.6)", site.Function, n, site.Records))
			}
		case GuardRoleComposer, GuardRoleReader:
			if len(site.Hosts) > 0 || site.Records != 0 {
				s.add(site.File, fn.Pos(), "c", fmt.Sprintf("%s is a %s: it names no host and records nothing", site.Function, site.Role))
			}
		default:
			s.add(site.File, fn.Pos(), "c", fmt.Sprintf("%s has role %q", site.Function, site.Role))
		}
	}
	for _, h := range guard.CountedHosts() {
		if !counted[h] {
			s.add(guardDomainDir+"/registry.go", token.NoPos, "c", fmt.Sprintf("counted host %q has no registered host site in internal/ops.GuardCallSites: its guards are never evaluated anywhere the build can see", h))
		}
	}
}

// ruleD: every switch is checked, here or by another scan; every
// production call of a switch's counting function is a registered site,
// and every registered site still counts.
func (s *guardScan) ruleD(t guardScanTables, files []string) {
	switches := map[guard.Key]bool{}
	for _, g := range t.registry {
		if g.Family == guard.FamilySwitch {
			switches[g.Key] = false
		}
	}
	countingCalls, registered := map[string][]guard.Key{}, map[string]bool{}
	for _, site := range t.switches {
		countingCalls[site.Call] = append(countingCalls[site.Call], site.Guards...)
		registered[site.File+"|"+site.Function+"|"+site.Call] = true
	}
	for _, rel := range files {
		eachFunc(s.parsed[rel], func(fn string, body ast.Node) {
			ast.Inspect(body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := terminalName(call.Fun)
				if g, counts := countingCalls[name]; counts && !registered[rel+"|"+fn+"|"+name] {
					s.add(rel, call.Pos(), "d", fmt.Sprintf("%s counts a refusal of %s through %s and is not registered in internal/ops.GuardSwitchSites", fnOrPackage(fn), switchKeys(g), name))
				}
				return true
			})
		})
	}
	for _, site := range t.switches {
		if len(site.Guards) == 0 {
			s.add(site.File, token.NoPos, "d", fmt.Sprintf("the switch site %s names no switch", site.Function))
			continue
		}
		for _, g := range site.Guards {
			if _, ok := switches[g]; !ok {
				s.add(site.File, token.NoPos, "d", fmt.Sprintf("a switch site registers %s, which is not a registered switch", g))
				continue
			}
			switches[g] = true
		}
		file, err := s.parse(site.File)
		if err != nil {
			s.add(site.File, token.NoPos, "d", fmt.Sprintf("%s's site %s: cannot parse the file: %v", switchKeys(site.Guards), site.Function, err))
			continue
		}
		fn := findFunc(file, site.Function)
		if fn == nil {
			s.add(site.File, token.NoPos, "d", fmt.Sprintf("%s's site %s is gone from the file", switchKeys(site.Guards), site.Function))
			continue
		}
		n := 0
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && terminalName(call.Fun) == site.Call {
				n++
			}
			return true
		})
		if n != site.Calls {
			s.add(site.File, fn.Pos(), "d", fmt.Sprintf("%s calls %s %d time(s), registered %d time(s) -- a switch's refusal that is no longer counted leaves its event counter silent", site.Function, site.Call, n, site.Calls))
		}
	}
	var keys []string
	for k := range switches {
		keys = append(keys, string(k))
	}
	sort.Strings(keys)
	for _, k := range keys {
		key := guard.Key(k)
		if !switches[key] && guardSwitchesScannedElsewhere[key] == "" {
			s.add(guardDomainDir+"/registry.go", token.NoPos, "d", fmt.Sprintf("switch %s has no registered call site in internal/ops.GuardSwitchSites and no other scan", key))
		}
	}
}

// switchKeys names the switches a site counts, each once, for a
// violation's detail.
func switchKeys(keys []guard.Key) string {
	seen := map[guard.Key]bool{}
	var names []string
	for _, k := range keys {
		if !seen[k] {
			seen[k] = true
			names = append(names, string(k))
		}
	}
	return strings.Join(names, ", ")
}

// ruleE: every guard has one refusal test, the test exists, and a
// case-counted guard's test names its key.
func (s *guardScan) ruleE(t guardScanTables) error {
	constNames, err := guardKeyConstNames(s.root)
	if err != nil {
		return err
	}
	byGuard := map[guard.Key][]GuardRefusalTest{}
	for _, rt := range t.tests {
		byGuard[rt.Guard] = append(byGuard[rt.Guard], rt)
	}
	known := map[guard.Key]bool{}
	for _, g := range t.registry {
		known[g.Key] = true
		entries := byGuard[g.Key]
		if len(entries) != 1 {
			s.add(guardDomainDir+"/registry.go", token.NoPos, "e", fmt.Sprintf("%s has %d refusal test(s) in internal/ops.GuardRefusalTests, want exactly one -- each guard has a test that drives it to refuse (§33.6)", g.Key, len(entries)))
			continue
		}
		rt := entries[0]
		file, err := s.parse(rt.File)
		if err != nil {
			s.add(rt.File, token.NoPos, "e", fmt.Sprintf("%s's refusal test: cannot parse the file: %v", g.Key, err))
			continue
		}
		fn := findFunc(file, rt.Function)
		if fn == nil {
			s.add(rt.File, token.NoPos, "e", fmt.Sprintf("%s's refusal test %s is gone from the file", g.Key, rt.Function))
			continue
		}
		if g.Counting != guard.CountingCase {
			continue
		}
		name := constNames[g.Key]
		if name == "" {
			s.add(guardDomainDir, token.NoPos, "e", fmt.Sprintf("%s has no Key constant in %s", g.Key, guardDomainDir))
			continue
		}
		if !namesIdent(fn.Body, name) {
			s.add(rt.File, fn.Pos(), "e", fmt.Sprintf("%s does not name %s: a case-counted guard's refusal test drives that guard", rt.Function, name))
		}
	}
	for _, rt := range t.tests {
		if !known[rt.Guard] {
			s.add(rt.File, token.NoPos, "e", fmt.Sprintf("a refusal test is registered for %s, which is not a registered guard", rt.Guard))
		}
	}
	return nil
}

// importNames maps each name file imports a package under to its path;
// blank and dot imports are left out.
func importNames(file *ast.File) map[string]string {
	out := map[string]string{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name == "_" || name == "." {
			continue
		}
		out[name] = path
	}
	return out
}

// eachFunc calls f with every top-level function's name and body, then
// with "" and every package-level declaration.
func eachFunc(file *ast.File, f func(fn string, body ast.Node)) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				f(d.Name.Name, d.Body)
			}
		case *ast.GenDecl:
			f("", d)
		}
	}
}

func fnOrPackage(fn string) string {
	if fn == "" {
		return "a package-level declaration"
	}
	return fn
}

// guardLiteralType is the tracked type expr names, read in the package
// directory dir with imports, or "".
func guardLiteralType(dir string, imports map[string]string, expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		switch {
		case dir == reviewDomainDir && x.Name == "floor":
			return guardTypeFloor
		case dir == reviewDomainDir && x.Name == "Blocker":
			return guardTypeBlocker
		case dir == autoapprovalDomainDir && x.Name == "UnmetCriterion":
			return guardTypeCriterion
		}
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		if !ok {
			return ""
		}
		switch {
		case imports[pkg.Name] == reviewDomainImportPath && x.Sel.Name == "Blocker":
			return guardTypeBlocker
		case imports[pkg.Name] == autoapprovalDomainImportPath && x.Sel.Name == "UnmetCriterion":
			return guardTypeCriterion
		}
	}
	return ""
}

// guardElementType is the tracked element type of a slice, array or map
// literal's type, whose elements may elide it, or "".
func guardElementType(dir string, imports map[string]string, expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.ArrayType:
		elt := x.Elt
		if star, ok := elt.(*ast.StarExpr); ok {
			elt = star.X
		}
		return guardLiteralType(dir, imports, elt)
	case *ast.MapType:
		v := x.Value
		if star, ok := v.(*ast.StarExpr); ok {
			v = star.X
		}
		return guardLiteralType(dir, imports, v)
	}
	return ""
}

// countRecorderCalls counts the calls in body of the case recorder: a
// Record or RecordAndCount method on a value held under a recorder's name.
func countRecorderCalls(body ast.Node) int {
	n := 0
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && guardRecorderMethods[sel.Sel.Name] && guardRecorderHolders[terminalName(sel.X)] {
			n++
		}
		return true
	})
	return n
}

// namesIdent reports whether node names name, bare or as a selector.
func namesIdent(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			found = found || x.Name == name
		case *ast.SelectorExpr:
			found = found || x.Sel.Name == name
		}
		return !found
	})
	return found
}

// declaredStringConsts reads dir's non-test files under root: every
// constant declared with type typeName and a string literal value, by
// name.
func declaredStringConsts(root, dir, typeName string) (map[string]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
	if err != nil {
		return nil, fmt.Errorf("ops: read %s: %w", dir, err)
	}
	out := map[string]string{}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(dir), e.Name()), nil, 0)
		if err != nil {
			return nil, fmt.Errorf("ops: parse %s/%s: %w", dir, e.Name(), err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				typ, ok := vs.Type.(*ast.Ident)
				if !ok || typ.Name != typeName {
					continue
				}
				for i, id := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					if v, err := strconv.Unquote(lit.Value); err == nil {
						out[id.Name] = v
					}
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ops: %s declares no %s constant: the parse is broken, not the tree", dir, typeName)
	}
	return out, nil
}

// guardKeyConstNames maps each guard.Key value internal/domain/guard
// declares to its constant's name.
func guardKeyConstNames(root string) (map[guard.Key]string, error) {
	byName, err := declaredStringConsts(root, guardDomainDir, "Key")
	if err != nil {
		return nil, err
	}
	out := map[guard.Key]string{}
	for name, value := range byName {
		out[guard.Key(value)] = name
	}
	return out, nil
}
