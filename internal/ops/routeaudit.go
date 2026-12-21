package ops

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// This file is technical plan §51.2's check. §13.3 writes audit_log in the
// transaction of every authorized state change; nothing failed a writing
// route that recorded none, and that is how the writes of sandbox secrets,
// provider credentials, the OpenCode config, repository settings and
// workflow definitions came to audit nothing. CheckRouteAudits reads one
// register, RouteAudits: every route the control plane registers with a
// writing method is bound there to the audit actions its handler records,
// or exempt with one of a closed list of kinds and a reason. So is every GET
// route WritingGETs names: a GET whose handler changes state anyway (an
// OAuth callback, a poll that completes a link), which no method reveals. A
// writing route the register does not name fails the build, and so does an
// entry that no longer names a writing route.
//
// What the check proves, and what it does not: a bound action must be
// dotted (resource.verb, a closed list of older undotted actions aside) and
// recorded somewhere in the production code, as a string literal or as the
// literal prefix of an action computed at run time ("plan." + verdict), so
// a typo or a removed action fails here; that a route's handler records its
// action in the change's own transaction is what each write's own
// integration test proves, never this static check, and the audited writes'
// test also reads each route's entry here for the action its row records.

// The kinds of exemption a writing route may carry: a closed list (§51.2).
const (
	// ExemptLaterStep: a later plan row owns the route's audit, and names
	// it until that row ships. LaterStep names the row by its title.
	ExemptLaterStep = "later_step"
	// ExemptSandbox: the session's sandbox calls the route with its own
	// session token, never a person; what it writes is the session's own
	// record (its events, verdicts and outcomes).
	ExemptSandbox = "sandbox"
	// ExemptProvider: an external system's delivery (a webhook), verified
	// by its signature; what it changes is the work it starts, recorded as
	// the sessions, turns and events it creates.
	ExemptProvider = "provider"
	// ExemptOAuthClient: a step of an MCP client's OAuth protocol; the
	// person's consent and revocation are audited on their own routes.
	ExemptOAuthClient = "oauth_client"
	// ExemptMCPTransport: the MCP transport; every tool reaches its REST
	// twin, which is bound on its own and stamps the grant on its row.
	ExemptMCPTransport = "mcp_transport"
	// ExemptOwnCredential: the caller's own sign-in material, never a state
	// another person relies on.
	ExemptOwnCredential = "own_credential"
	// ExemptSessionContent: content a participant adds to a session, the
	// stored row naming its author.
	ExemptSessionContent = "session_content"
	// ExemptNoState: the route stores nothing.
	ExemptNoState = "no_state"
)

// exemptionKinds is the closed list CheckRouteAudits accepts.
var exemptionKinds = map[string]bool{
	ExemptLaterStep:      true,
	ExemptSandbox:        true,
	ExemptProvider:       true,
	ExemptOAuthClient:    true,
	ExemptMCPTransport:   true,
	ExemptOwnCredential:  true,
	ExemptSessionContent: true,
	ExemptNoState:        true,
}

// writingMethods are the methods whose routes the register must name.
var writingMethods = map[string]bool{"POST": true, "PUT": true, "PATCH": true, "DELETE": true}

// writingGETMethod is the one reading method a route of WritingGETs carries.
const writingGETMethod = "GET"

// RouteAudit is one entry of the register: a writing route, exactly as
// ScanRegisteredRoutes reports it ("METHOD /path"), and either the audit
// actions its handler records or an exemption.
type RouteAudit struct {
	Route string
	// Actions are the audit_log actions the route's handler records when it
	// changes state. Empty when the route is exempt.
	Actions []string
	// Exempt is one of the Exempt* kinds, empty when the route is bound.
	Exempt string
	// Reason says why the route records no audit row; required when exempt.
	Reason string
	// LaterStep is the title of the plan row that owns the route's audit,
	// as the plan's Step table prints it before any shipped note; required
	// for ExemptLaterStep, empty otherwise.
	LaterStep string
}

// The kinds of RouteAuditError.
const (
	// RouteAuditErrUnbound: a writing route the register does not name.
	RouteAuditErrUnbound = "unbound"
	// RouteAuditErrStale: an entry naming no registered writing route, or a
	// writing GET naming no registered GET route.
	RouteAuditErrStale = "stale"
	// RouteAuditErrDuplicate: a route named by two entries, or twice among
	// the writing GETs.
	RouteAuditErrDuplicate = "duplicate"
	// RouteAuditErrShape: an entry with both actions and an exemption, or
	// neither, or a LaterStep outside ExemptLaterStep.
	RouteAuditErrShape = "shape"
	// RouteAuditErrUnknownKind: an exemption outside the closed list.
	RouteAuditErrUnknownKind = "unknown_kind"
	// RouteAuditErrReason: an exemption whose reason is too short or a
	// stock non-answer.
	RouteAuditErrReason = "reason"
	// RouteAuditErrActionShape: an action that is not dotted lower snake
	// case, nor one of the undotted actions.
	RouteAuditErrActionShape = "action_shape"
	// RouteAuditErrActionUnrecorded: an action no production code carries.
	RouteAuditErrActionUnrecorded = "action_unrecorded"
	// RouteAuditErrLaterStep: a later_step exemption naming no plan row,
	// or a row that has shipped.
	RouteAuditErrLaterStep = "later_step"
)

// RouteAuditError is one way the register and the routes part.
type RouteAuditError struct {
	Kind   string
	Route  string
	Detail string
}

func (e RouteAuditError) Error() string {
	return fmt.Sprintf("%s %q: %s", e.Kind, e.Route, e.Detail)
}

// actionShape is an audit action's form: lower snake case words joined by
// dots, a resource and a verb at least (resource.verb). A bare word is a
// JSON key or a permission as often as an action, so it is no action unless
// undottedActions names it.
var actionShape = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// undottedActions are the older actions that have no resource part: a closed
// list, never grown.
var undottedActions = map[string]bool{"merge_pr": true}

// isActionShaped reports whether a has an action's form, or is one of the
// undotted actions.
func isActionShaped(a string) bool {
	return actionShape.MatchString(a) || undottedActions[a]
}

// AuditActionLiterals is what ScanAuditActionLiterals finds: every string
// literal of the production code shaped like an action, and every literal
// prefix ending in a dot that is joined to a computed suffix.
type AuditActionLiterals struct {
	Literals map[string]bool
	Prefixes map[string]bool
}

// recorded reports whether action is one of the literals, or a prefix
// followed by at least one more character.
func (l AuditActionLiterals) recorded(action string) bool {
	if l.Literals[action] {
		return true
	}
	for p := range l.Prefixes {
		if len(action) > len(p) && strings.HasPrefix(action, p) {
			return true
		}
	}
	return false
}

// ScanAuditActionLiterals walks every non-test .go file under roots, but
// none under a directory skip names, and collects the action-shaped string
// literals and the dotted prefixes of `"prefix." + expr` concatenations.
// The register's own directory is skipped by its caller: its entries carry
// every action they bind, so scanning it would find each one recorded.
func ScanAuditActionLiterals(skip []string, roots ...string) (AuditActionLiterals, error) {
	out := AuditActionLiterals{Literals: map[string]bool{}, Prefixes: map[string]bool{}}
	skipped := make(map[string]bool, len(skip))
	for _, s := range skip {
		skipped[filepath.Clean(s)] = true
	}
	fset := token.NewFileSet()
	for _, root := range roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if skipped[filepath.Clean(p)] {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			file, perr := parser.ParseFile(fset, p, nil, 0)
			if perr != nil {
				return fmt.Errorf("ops: parse %s: %w", p, perr)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BinaryExpr:
					if n.Op != token.ADD {
						return true
					}
					if v, ok := stringLiteralValue(n.X); ok && strings.HasSuffix(v, ".") && actionShape.MatchString(v+"x") {
						out.Prefixes[v] = true
					}
				case *ast.BasicLit:
					if n.Kind != token.STRING {
						return true
					}
					if v, err := strconv.Unquote(n.Value); err == nil && isActionShaped(v) {
						out.Literals[v] = true
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			return AuditActionLiterals{}, err
		}
	}
	return out, nil
}

// shippedTitle matches a plan row title's note that every pull request of
// the row has shipped: "(shipped)", "all shipped", or "PRs 1-N of N
// shipped" / "PRs 1 to N of N shipped" with the same N.
var (
	shippedWhole = regexp.MustCompile(`\(shipped\b|\ball shipped\b`)
	shippedPRs   = regexp.MustCompile(`\bPRs? 1(?:-| to )(\d+) of (\d+) shipped\b`)
)

// planRowShipped reports whether a plan row's title says the row has
// shipped in full.
func planRowShipped(title string) bool {
	if shippedWhole.MatchString(title) {
		return true
	}
	for _, m := range shippedPRs.FindAllStringSubmatch(title, -1) {
		if m[1] == m[2] {
			return true
		}
	}
	return false
}

// findPlanRow returns the number and title of the plan row whose title is
// laterStep, alone or followed by " (" and a note, and false when no row
// or more than one has that title.
func findPlanRow(titles map[string]string, laterStep string) (string, string, bool) {
	var num, title string
	found := 0
	for n, t := range titles {
		if t == laterStep || strings.HasPrefix(t, laterStep+" (") {
			num, title = n, t
			found++
		}
	}
	return num, title, found == 1
}

// CheckRouteAudits returns every RouteAuditError between the registered
// routes (as ScanRegisteredRoutes returns them), the register, the GET routes
// whose handlers write (writingGETs, "GET /path"), the action literals the
// production code carries and the plan's Step titles (row number to title),
// sorted: none is the passing state.
func CheckRouteAudits(registered map[string]RegisteredRoute, register []RouteAudit, writingGETs []string, actions AuditActionLiterals, planTitles map[string]string) []RouteAuditError {
	var errs []RouteAuditError
	add := func(kind, route, detail string) {
		errs = append(errs, RouteAuditError{Kind: kind, Route: route, Detail: detail})
	}

	writesOnGET := map[string]bool{}
	for _, key := range writingGETs {
		if writesOnGET[key] {
			add(RouteAuditErrDuplicate, key, "named twice in WritingGETs: keep one")
			continue
		}
		writesOnGET[key] = true
		if reg, ok := registered[key]; !ok || reg.Method != writingGETMethod {
			add(RouteAuditErrStale, key, "a writing GET names no GET route the control plane registers: drop it from WritingGETs, or correct its GET /path")
		}
	}
	writing := func(key string, reg RegisteredRoute) bool {
		return writingMethods[reg.Method] || (reg.Method == writingGETMethod && writesOnGET[key])
	}

	named := map[string]bool{}
	for _, e := range register {
		if named[e.Route] {
			add(RouteAuditErrDuplicate, e.Route, "named by more than one RouteAudits entry: keep one")
			continue
		}
		named[e.Route] = true

		reg, ok := registered[e.Route]
		if !ok || !writing(e.Route, reg) {
			add(RouteAuditErrStale, e.Route, "names no writing route the control plane registers: drop the entry, or correct its METHOD /path (a GET whose handler writes is listed in WritingGETs)")
		}

		switch {
		case len(e.Actions) > 0 && e.Exempt != "":
			add(RouteAuditErrShape, e.Route, "names audit actions and an exemption: a route is one or the other")
			continue
		case len(e.Actions) == 0 && e.Exempt == "":
			add(RouteAuditErrShape, e.Route, "names neither an audit action nor an exemption")
			continue
		case e.LaterStep != "" && e.Exempt != ExemptLaterStep:
			add(RouteAuditErrShape, e.Route, fmt.Sprintf("names a later plan row with exemption %q: only %s names one", e.Exempt, ExemptLaterStep))
			continue
		}

		for _, a := range e.Actions {
			switch {
			case !isActionShaped(a):
				add(RouteAuditErrActionShape, e.Route, fmt.Sprintf("action %q is not dotted lower snake case (resource.verb), nor one of the undotted actions", a))
			case !actions.recorded(a):
				add(RouteAuditErrActionUnrecorded, e.Route, fmt.Sprintf("action %q is carried by no production string literal: the handler records another action, or none", a))
			}
		}
		if e.Exempt == "" {
			continue
		}

		if !exemptionKinds[e.Exempt] {
			add(RouteAuditErrUnknownKind, e.Route, fmt.Sprintf("exemption %q is not one of the closed list of kinds (technical plan §51.2)", e.Exempt))
			continue
		}
		reason := strings.TrimSpace(e.Reason)
		switch {
		case len(reason) < minExemptionReasonLen:
			add(RouteAuditErrReason, e.Route, fmt.Sprintf("a reason of at least %d characters says why the route records no audit row", minExemptionReasonLen))
		case reasonClausesAllVacuous(reason):
			add(RouteAuditErrReason, e.Route, fmt.Sprintf("reason %q is a stock non-answer, not why the route records no audit row", e.Reason))
		}
		if e.Exempt != ExemptLaterStep {
			continue
		}
		num, title, ok := findPlanRow(planTitles, e.LaterStep)
		switch {
		case !ok:
			add(RouteAuditErrLaterStep, e.Route, fmt.Sprintf("no single plan row is titled %q: a later_step exemption names the plan row that owns the audit, by its title, and fails once that row is renamed, renumbered or removed", e.LaterStep))
		case planRowShipped(title):
			add(RouteAuditErrLaterStep, e.Route, fmt.Sprintf("plan row %s (%q) has shipped: bind the route to the action it now records", num, e.LaterStep))
		}
	}

	for key, reg := range registered {
		if !writing(key, reg) || named[key] {
			continue
		}
		add(RouteAuditErrUnbound, key, fmt.Sprintf("registered at %s:%d as a writing route, bound to no audit action and not exempt: record an audit row in its transaction and bind it in RouteAudits (internal/ops/routeaudit_register.go), or exempt it with a reason (technical plan §51.2)", reg.File, reg.Line))
	}

	sort.Slice(errs, func(i, j int) bool {
		if errs[i].Route != errs[j].Route {
			return errs[i].Route < errs[j].Route
		}
		if errs[i].Kind != errs[j].Kind {
			return errs[i].Kind < errs[j].Kind
		}
		return errs[i].Detail < errs[j].Detail
	})
	return errs
}
