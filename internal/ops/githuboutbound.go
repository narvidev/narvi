package ops

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/narvidev/narvi/internal/platform"
)

// platformImportPath is the package that owns §12.5's GitHub outbound axis
// -- the one place allowed to read the bot credential and build its typed
// holder.
const platformImportPath = "github.com/narvidev/narvi/internal/platform"

// GitHubOutboundViolation is one place the source breaks §12.5's rule that
// the GitHub bot credential reaches its consumers only as
// *platform.GitHubOutboundConfig, built by platform.Load. Rule names the
// check that caught it:
//
//   - "a": the bot token's environment variable is named in a string
//     literal outside internal/platform (non-test code) -- someone reading
//     the variable around Load.
//   - "b": platform.GitHubOutboundConfig is named outside internal/platform
//     other than behind a pointer (a composite literal, new(), a value
//     variable -- each a config Load never validated), or its constructors
//     are referenced from non-test code outside internal/platform, where
//     Load is the only legitimate caller.
//   - "c": the composition root (non-test controlplane/*.go) unwraps the
//     token with .BotToken() -- it must hand consumers the typed config,
//     never the string.
//   - "d": a non-test file that unwraps the token is not classified in
//     GitHubOutboundSites, or does not stop as its class says while GitHub
//     outbound is off at runtime (ScanGitHubOutboundSites).
type GitHubOutboundViolation struct {
	File   string // slash-separated, relative to the scanned root
	Line   int
	Rule   string
	Detail string
}

func (v GitHubOutboundViolation) String() string {
	return fmt.Sprintf("%s:%d: rule (%s): %s", v.File, v.Line, v.Rule, v.Detail)
}

// ScanGitHubOutbound walks every .go file under root (skipping testdata,
// vendor, node_modules and .git) and returns every GitHubOutboundViolation,
// sorted. It is the backstop behind what the compiler already enforces --
// no string field for the token on platform.Config, and constructors that
// refuse a nil config -- for the shapes a type cannot rule out.
//
// The variable's name is discovered from platform.Load's own behaviour,
// not written here: loading with GitHub outbound declared on and no token
// reports it as the one missing variable with a RequiredBy reason (rule R4).
// So this file names it nowhere, and needs no exemption from rule (a).
func ScanGitHubOutbound(root string) ([]GitHubOutboundViolation, error) {
	tokenVar, err := gitHubBotTokenEnvVar()
	if err != nil {
		return nil, err
	}

	var violations []GitHubOutboundViolation
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "vendor", "node_modules", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "internal/platform/") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return fmt.Errorf("ops: parse %s: %w", path, parseErr)
		}
		isTest := strings.HasSuffix(rel, "_test.go")
		inControlplane := !strings.Contains(strings.TrimPrefix(rel, "controlplane/"), "/") && strings.HasPrefix(rel, "controlplane/")
		violations = append(violations, scanGitHubOutboundFile(fset, file, rel, tokenVar, isTest, inControlplane)...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].File != violations[j].File {
			return violations[i].File < violations[j].File
		}
		return violations[i].Line < violations[j].Line
	})
	return violations, nil
}

// scanGitHubOutboundFile applies the three rules to one parsed file.
func scanGitHubOutboundFile(fset *token.FileSet, file *ast.File, rel, tokenVar string, isTest, inControlplane bool) []GitHubOutboundViolation {
	var out []GitHubOutboundViolation
	add := func(pos token.Pos, rule, detail string) {
		out = append(out, GitHubOutboundViolation{File: rel, Line: fset.Position(pos).Line, Rule: rule, Detail: detail})
	}

	// The local name(s) internal/platform is imported under in this file.
	platformNames := map[string]bool{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != platformImportPath {
			continue
		}
		switch {
		case imp.Name == nil:
			platformNames["platform"] = true
		case imp.Name.Name == ".":
			add(imp.Pos(), "b", "internal/platform is dot-imported, so GitHubOutboundConfig could be named without its package")
		case imp.Name.Name != "_":
			platformNames[imp.Name.Name] = true
		}
	}

	// Every platform.GitHubOutboundConfig that IS behind a pointer.
	pointed := map[*ast.SelectorExpr]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if star, ok := n.(*ast.StarExpr); ok {
			if sel, ok := star.X.(*ast.SelectorExpr); ok {
				pointed[sel] = true
			}
		}
		return true
	})

	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			if isTest || n.Kind != token.STRING {
				return true
			}
			if value, err := strconv.Unquote(n.Value); err == nil && strings.Contains(value, tokenVar) {
				add(n.Pos(), "a", tokenVar+" is named outside internal/platform: only platform.Load reads it")
			}
		case *ast.SelectorExpr:
			if pkg, ok := n.X.(*ast.Ident); ok && platformNames[pkg.Name] {
				switch n.Sel.Name {
				case "GitHubOutboundConfig":
					if !pointed[n] {
						add(n.Pos(), "b", "platform.GitHubOutboundConfig named other than behind a pointer -- a value Load never validated")
					}
				case "NewGitHubOutboundConfig", "MustNewGitHubOutboundConfig":
					if !isTest {
						add(n.Pos(), "b", "platform."+n.Sel.Name+" referenced outside internal/platform in non-test code -- platform.Load is its only production caller")
					}
				}
			}
			if inControlplane && !isTest && n.Sel.Name == "BotToken" {
				add(n.Pos(), "c", ".BotToken() in the composition root -- hand consumers the typed *platform.GitHubOutboundConfig, never the string")
			}
		}
		return true
	})
	return out
}

// gitHubBotTokenEnvVar returns the bot token's environment variable name as
// platform.Load reports it: loading with GitHub outbound declared on and
// nothing else set, it is the one missing variable that carries a
// RequiredBy reason.
func gitHubBotTokenEnvVar() (string, error) {
	loadErr := probeLoad(map[string]string{
		platform.StageEnvVarName: string(platform.StageProduction),
		"NARVI_OUTBOUND_ENABLED": "github",
	})
	for _, leaf := range flattenJoinedErrors(loadErr) {
		var missing *platform.MissingRequiredEnvError
		if errors.As(leaf, &missing) && missing.RequiredBy != "" {
			return missing.EnvVar, nil
		}
	}
	return "", fmt.Errorf("ops: platform.Load reported no variable required by GitHub outbound (got %v) -- the outbound guard cannot name the bot token", loadErr)
}

// The classes of a GitHubOutboundSite: how a file that unwraps the bot
// token stops calling GitHub while GitHub outbound is off at runtime
// (technical plan §40.2's amendment), as the environment's off stops it.
const (
	// SiteHeldLane is an outbox notifier of a GitHub kind: the outbox holds
	// its rows in the switch lane while GitHub outbound is off, so its
	// delivery never runs (outboxworker's surface table).
	SiteHeldLane = "held_lane"
	// SiteWorkerTick is a background worker whose tick reads the switch
	// first and does nothing while it is off: ReadIn names
	// platformswitch.OutboundGitHub in a call to On.
	SiteWorkerTick = "worker_tick"
	// SiteIngress is reached only from the GitHub webhook, whose route
	// gate refuses every request while GitHub ingress -- which GitHub
	// outbound's off implies -- is off.
	SiteIngress = "ingress"
	// SiteReadsSwitch is a request-time bot call: ReadIn calls
	// GitHubOutbound( and takes the environment's nil branch on nil.
	SiteReadsSwitch = "reads_switch"
)

// GitHubOutboundSite classifies one non-test file outside internal/platform
// and the composition root that calls .BotToken() (rule d of
// ScanGitHubOutboundSites).
type GitHubOutboundSite struct {
	File  string // slash-separated, relative to the repository root
	Class string
	// ReadIn, for SiteWorkerTick and SiteReadsSwitch, is the function or
	// method of File that reads the switch. Every .BotToken() call of File
	// must sit in ReadIn or in one of Reached: the functions that make
	// the bot call with the configuration ReadIn read, never one of their
	// own.
	ReadIn  string
	Reached []string
	Reason  string
}

// GitHubOutboundSites registers every file that unwraps the GitHub bot
// token, with how its bot calls stop while GitHub outbound is off at
// runtime. A new file calling .BotToken() fails the build until it is
// registered here.
var GitHubOutboundSites = []GitHubOutboundSite{
	{File: "internal/adapters/outbound/githubapi/handoffnotifier.go", Class: SiteHeldLane, Reason: "github_handoff delivery: held in the switch lane"},
	{File: "internal/adapters/outbound/githubapi/notifier.go", Class: SiteHeldLane, Reason: "github comment delivery: held in the switch lane"},
	{File: "internal/adapters/outbound/githubapi/previewlinknotifier.go", Class: SiteHeldLane, Reason: "github_preview_link delivery: held in the switch lane"},
	{File: "internal/adapters/outbound/githubapi/releasemanifestnotifier.go", Class: SiteHeldLane, Reason: "release_manifest delivery: held in the switch lane"},
	{File: "internal/adapters/outbound/githubapi/verdictnotifier.go", Class: SiteHeldLane, Reason: "github_verdict delivery: held in the switch lane"},
	{File: "internal/app/outboxworker/descriptionautofix.go", Class: SiteHeldLane, Reason: "github_description_autofix delivery: held in the switch lane"},
	{File: "internal/app/outboxworker/reviewcheck.go", Class: SiteHeldLane, Reason: "review check run delivery: held in the switch lane"},
	{File: "internal/app/outboxworker/sentinelautofix.go", Class: SiteHeldLane, Reason: "sentinel_auto_fix delivery: held in the switch lane"},
	{File: "internal/adapters/inbound/github/handler.go", Class: SiteIngress, Reason: "the GitHub webhook handler, behind the ingress gate"},
	{File: "internal/adapters/inbound/github/releasemanifest.go", Class: SiteIngress, Reason: "the release manifest enqueue, run by the GitHub webhook handler"},
	{
		File: "internal/app/automerge/worker.go", Class: SiteWorkerTick, ReadIn: "PumpOnce", Reached: []string{"mergeCandidate"},
		Reason: "the auto-merge worker's tick reads the switch before listing any candidate",
	},
	{
		File: "internal/app/releasereview/worker.go", Class: SiteWorkerTick, ReadIn: "PumpOnce", Reached: []string{"process"},
		Reason: "the release-manifest worker's tick reads the switch before any purge or claim",
	},
	{File: "internal/app/sessionactor/pushpr.go", Class: SiteReadsSwitch, ReadIn: "createSentinelFixPRBestEffort", Reason: "a sentinel fix session opening its pull request"},
	{File: "internal/app/sessionactor/reviewcontextcheck.go", Class: SiteReadsSwitch, ReadIn: "compareReviewContext", Reason: "a queued review attempt's context check"},
	{File: "internal/app/sessionactor/reviewretrigger.go", Class: SiteReadsSwitch, ReadIn: "fetchAutoRetriggerReviewContext", Reason: "the automatic re-review's pull request read"},
	{File: "internal/adapters/inbound/httpapi/sessionresult.go", Class: SiteReadsSwitch, ReadIn: "freshnessDeps", Reason: "a session result's freshness read"},
	{File: "internal/adapters/inbound/httpapi/reviewreadout.go", Class: SiteReadsSwitch, ReadIn: "GetReviewReadout", Reason: "the review readout's pull request and diff reads"},
	{File: "internal/adapters/inbound/httpapi/reviewretrigger.go", Class: SiteReadsSwitch, ReadIn: "RetriggerReview", Reason: "the re-review button's prefetch"},
	{File: "internal/adapters/inbound/httpapi/reviewverdict.go", Class: SiteReadsSwitch, ReadIn: "PostReviewVerdict", Reason: "the verdict tool's diff read for anchoring"},
	{
		File: "internal/app/decisioninbox/aggregate.go", Class: SiteReadsSwitch, ReadIn: "Build", Reached: []string{"computeRealEligibility"},
		Reason: "the decision inbox reads the switch once per load and reads required checks per row with what it read",
	},
}

// ScanGitHubOutboundSites applies rule d over every non-test .go file under
// root but internal/platform and the composition root (rule c's): each
// file calling .BotToken() has exactly one GitHubOutboundSites entry, each
// entry's file calls it, and a worker_tick or reads_switch entry's ReadIn
// reads the switch, with every bot call of the file in ReadIn or Reached.
func ScanGitHubOutboundSites(root string) ([]GitHubOutboundViolation, error) {
	return scanGitHubOutboundSites(root, GitHubOutboundSites)
}

// botTokenCall is one .BotToken() call: its line and the top-level
// function or method it sits in ("" outside any).
type botTokenCall struct {
	line int
	fn   string
}

func scanGitHubOutboundSites(root string, sites []GitHubOutboundSite) ([]GitHubOutboundViolation, error) {
	var out []GitHubOutboundViolation
	add := func(file string, line int, detail string) {
		out = append(out, GitHubOutboundViolation{File: file, Line: line, Rule: "d", Detail: detail})
	}

	fset := token.NewFileSet()
	calls := map[string][]botTokenCall{}
	parsed := map[string]*ast.File{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "testdata", "vendor", "node_modules", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		inControlplane := strings.HasPrefix(rel, "controlplane/") && !strings.Contains(strings.TrimPrefix(rel, "controlplane/"), "/")
		if strings.HasPrefix(rel, "internal/platform/") || inControlplane {
			return nil
		}
		src, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if !strings.Contains(string(src), "BotToken") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, src, 0)
		if parseErr != nil {
			return fmt.Errorf("ops: parse %s: %w", path, parseErr)
		}
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			ast.Inspect(decl, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && calledName(call) == "BotToken" {
					name := ""
					if fn != nil {
						name = fn.Name.Name
					}
					calls[rel] = append(calls[rel], botTokenCall{line: fset.Position(call.Pos()).Line, fn: name})
				}
				return true
			})
		}
		if len(calls[rel]) > 0 {
			parsed[rel] = file
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	bySite := map[string]GitHubOutboundSite{}
	for _, site := range sites {
		if _, dup := bySite[site.File]; dup {
			add(site.File, 0, "classified twice in GitHubOutboundSites")
			continue
		}
		bySite[site.File] = site
		file, ok := parsed[site.File]
		if !ok {
			add(site.File, 0, "classified in GitHubOutboundSites but calls no .BotToken() -- drop the entry")
			continue
		}
		switch site.Class {
		case SiteHeldLane, SiteIngress:
		case SiteWorkerTick, SiteReadsSwitch:
			checkSwitchRead(file, site, calls[site.File], add)
		default:
			add(site.File, 0, fmt.Sprintf("unknown class %q", site.Class))
		}
	}
	for rel, fileCalls := range calls {
		if _, ok := bySite[rel]; !ok {
			add(rel, fileCalls[0].line, ".BotToken() in a file GitHubOutboundSites does not classify -- register it as held_lane, worker_tick, ingress or reads_switch, so it stops while GitHub outbound is off at runtime (technical plan §40.2's amendment)")
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Detail < out[j].Detail
	})
	return out, nil
}

// checkSwitchRead checks a worker_tick or reads_switch site: ReadIn exists
// and reads the switch, and each bot call sits in ReadIn or Reached.
func checkSwitchRead(file *ast.File, site GitHubOutboundSite, fileCalls []botTokenCall, add func(string, int, string)) {
	fn := findFunc(file, site.ReadIn)
	switch {
	case fn == nil:
		add(site.File, 0, fmt.Sprintf("ReadIn %q is not a function of the file", site.ReadIn))
	case site.Class == SiteWorkerTick && !readsOutboundSwitch(fn):
		add(site.File, 0, fmt.Sprintf("%s does not read GitHub outbound's runtime off -- a worker's tick calls On(..., platformswitch.OutboundGitHub, ...) first", site.ReadIn))
	case site.Class == SiteReadsSwitch && !callsGitHubOutbound(fn):
		add(site.File, 0, fmt.Sprintf("%s does not call GitHubOutbound( -- a request-time bot call reads the switch and takes its nil branch while GitHub outbound is off at runtime", site.ReadIn))
	}
	for _, c := range fileCalls {
		if c.fn != site.ReadIn && !slices.Contains(site.Reached, c.fn) {
			add(site.File, c.line, fmt.Sprintf(".BotToken() in %s, which is neither ReadIn (%s) nor Reached -- read the switch there, or register it as reached with what ReadIn read", c.fn, site.ReadIn))
		}
	}
}

// readsOutboundSwitch reports whether body calls On with
// platformswitch.OutboundGitHub among its arguments.
func readsOutboundSwitch(body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || calledName(call) != "On" {
			return !found
		}
		for _, arg := range call.Args {
			if terminalName(arg) == "OutboundGitHub" {
				found = true
			}
		}
		return !found
	})
	return found
}

// callsGitHubOutbound reports whether body calls a function or method
// named GitHubOutbound.
func callsGitHubOutbound(body ast.Node) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && calledName(call) == "GitHubOutbound" {
			found = true
		}
		return !found
	})
	return found
}

// calledName is the name a call calls: f for f(), BotToken for
// a.b.BotToken().
func calledName(call *ast.CallExpr) string {
	return terminalName(call.Fun)
}
