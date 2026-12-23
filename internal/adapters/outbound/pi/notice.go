package pi

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// What pi's MCP support tells of the servers (docs/DECISIONS.md "How pi
// is given the agent configuration"). In a Narvi process only pi's MCP
// extension, which Narvi's loader runs (piruntime/extension/mcp.ts), sends
// a notice, an extension_ui_request whose method is notify: once every
// server it started has settled, the servers that failed (with the first
// line of the error), need a sign-in or have tools it does not offer, and,
// when the first run waited for them in vain, that some are still
// connecting. When a server has tools it does not offer, it also says,
// before the next run and once in the process, that no tool reaches them.
// The loader reports before every run, under mcpStatusKey, how many of each
// server's tools are declared and how many are not offered, so a tool a
// server adds after that is told too.
//
// A notice's text is never repeated, neither to the session nor in the
// sandbox log: an error's first line is often what the server answered.
// What is told of a server is its configured name, its state, and a cause,
// both from the closed lists below, in Narvi's own words (readNotice).
const (
	// mcpStatusKey is the loader's status key (STATUS_KEY in mcp.ts).
	mcpStatusKey = "narvi.mcp"
	// maxHeldNotices bounds the notices a process holds for its next turn.
	maxHeldNotices = 8
)

// mcpState is what a notice says of one configured server.
type mcpState string

const (
	mcpFailed      mcpState = "failed to start"
	mcpNeedsSignIn mcpState = "asks for a sign-in, which no one can do in a sandbox: check the credential its headers carry"
	mcpToolsLeft   mcpState = "is connected, but some of its tools are not offered: model providers refuse their parameters' names"
)

// mcpCause is why a server failed to start.
type mcpCause string

const (
	causeNoCommand     mcpCause = "its command, or the interpreter it names, was not found"
	causeNotExecutable mcpCause = "its command may not be run by the agent's user"
	causeClosed        mcpCause = "it ended, or closed the connection, before it was ready"
	causeTimeout       mcpCause = "it did not answer in time"
	causeUnreachable   mcpCause = "it could not be reached over the network"
	causeUnauthorized  mcpCause = "it answered that the request is not authorized (HTTP 401)"
	causeForbidden     mcpCause = "it refused the request (HTTP 403)"
	causeNotFound      mcpCause = "nothing answers at its url (HTTP 404)"
	causeClientError   mcpCause = "it refused the request (an HTTP 4xx status)"
	causeServerError   mcpCause = "it answered with an error of its own (an HTTP 5xx status)"
	causeVersion       mcpCause = "it speaks no version of MCP that pi supports"
	// causeOther is every other error: its text is not repeated.
	causeOther mcpCause = "its error is not repeated here, since it may quote what the server wrote"
)

// The forms pi and its MCP client write an error in (pi-mcp's transports,
// protocol/jsonrpc.js and client.js, and Node's spawn), read from the
// start of the text. A server's own JSON-RPC error is its message alone,
// so one written in such a form is read as that cause: it can name a wrong
// cause, never a text of its own.
var (
	mcpSpawnError = regexp.MustCompile(`^spawn .* (ENOENT|EACCES)$`)
	mcpHTTPError  = regexp.MustCompile(`^MCP HTTP request failed with status ([0-9]{3})(?::|$)`)
	mcpTimedOut   = regexp.MustCompile(`^MCP request timed out after [0-9]+ms$`)
)

// causeOf is the cause text, an error's first line, names.
func causeOf(text string) mcpCause {
	if m := mcpSpawnError.FindStringSubmatch(text); m != nil {
		if m[1] == "ENOENT" {
			return causeNoCommand
		}
		return causeNotExecutable
	}
	if m := mcpHTTPError.FindStringSubmatch(text); m != nil {
		switch status := m[1]; {
		case status == "401":
			return causeUnauthorized
		case status == "403":
			return causeForbidden
		case status == "404":
			return causeNotFound
		case status[0] == '4':
			return causeClientError
		case status[0] == '5':
			return causeServerError
		}
		return causeOther
	}
	switch {
	case mcpTimedOut.MatchString(text):
		return causeTimeout
	case text == "fetch failed":
		return causeUnreachable
	case text == "MCP server requires authentication":
		return causeUnauthorized
	case text == "MCP connection closed", text == "connection closed during setup", text == "write EPIPE":
		return causeClosed
	case strings.HasPrefix(text, "MCP server selected unsupported protocol version "),
		strings.HasPrefix(text, "MCP server supports none of this client's protocol versions: "):
		return causeVersion
	}
	return causeOther
}

// mcpReport is what a notice says of one configured server.
type mcpReport struct {
	server string
	state  mcpState
	// cause is set when state is mcpFailed.
	cause mcpCause
}

func (r mcpReport) String() string {
	text := "MCP server " + r.server + " " + string(r.state)
	if r.cause != "" {
		text += ": " + string(r.cause)
	}
	return text
}

// The notices that name no server, as Narvi says them.
const (
	noticeConnecting   = "some MCP servers are still connecting; their tools become available once connected"
	noticeLoadFailed   = "the support for MCP servers failed to load: no MCP server is available"
	noticeUnrecognized = "a problem with the MCP servers was reported in a form the sandbox does not recognize; the sandbox log has each server's state"
)

// readNotice is what pi's notice message says of servers, the configured
// ones: a report per server it names, at most one each, or, when it names
// none, one of the fixed texts above. It is nothing at all for the notice
// that tools are out of reach without codemode or tool_search, which no
// Narvi process offers: it names no server, and the loader's status, sent
// before the same run, names each one it is about (mcpServerStates).
// Nothing it returns holds any of message but a configured server's name.
func readNotice(message string, servers []string) (reports []mcpReport, general string) {
	switch {
	case strings.HasPrefix(message, "MCP servers are still connecting"):
		return nil, noticeConnecting
	case strings.HasPrefix(message, "MCP failed to load: "):
		return nil, noticeLoadFailed
	case strings.HasPrefix(message, "MCP tools are only reachable from the codemode or tool_search tool, "):
		return nil, ""
	}
	seen := map[string]bool{}
	for line := range strings.Lines(message) {
		// The line's end is kept: a server's error may be empty, and pi then
		// writes nothing after "failed: ".
		server, said, ok := strings.Cut(strings.TrimLeft(strings.TrimSuffix(line, "\n"), " "), ": ")
		if !ok || seen[server] || !slices.Contains(servers, server) {
			continue
		}
		r := mcpReport{server: server}
		text, failed := strings.CutPrefix(said, "failed: ")
		switch {
		case failed:
			r.state, r.cause = mcpFailed, causeOf(text)
		case said == "needs sign-in":
			r.state = mcpNeedsSignIn
		case strings.HasSuffix(said, " only reachable from codemode (parameter names providers reject)"):
			r.state = mcpToolsLeft
		default:
			continue
		}
		seen[server] = true
		reports = append(reports, r)
	}
	if len(reports) == 0 {
		return nil, noticeUnrecognized
	}
	return reports, ""
}

// uiRecord handles an extension_ui_request of l's that is a notice or
// the MCP loader's status, true when it was one; a dialog is the
// sub-agent channel's (dialogRequest).
func (a *Adapter) uiRecord(l *live, raw json.RawMessage) bool {
	var r struct {
		Method     string  `json:"method"`
		Message    string  `json:"message"`
		StatusKey  string  `json:"statusKey"`
		StatusText *string `json:"statusText"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return false
	}
	switch {
	case r.Method == "notify":
		a.notice(l, r.Message)
		return true
	case r.Method == "setStatus" && r.StatusKey == mcpStatusKey:
		if r.StatusText != nil && l.sub == nil {
			a.mcpServerStates(l, *r.StatusText)
		}
		return true
	}
	return false
}

// notice is one notice of l's, told as readNotice reads it. One it reads
// nothing in is dropped.
func (a *Adapter) notice(l *live, message string) {
	reports, general := readNotice(message, a.cfg.MCP.Servers)
	a.tell(l, reports, general)
}

// tell is what is said of l's servers, reports or else warning: logged, and
// told the turn running on l, or held for the next one l runs when none is,
// since pi reports a server's failure once its servers settled, which may
// be before the turn that started the process is on it, or after that turn
// ended. A sub-agent's process takes its primary's servers, so what its
// notices say is logged only. That a server has tools left out is told once
// in l, whichever of pi's notice and the loader's status says it first.
func (a *Adapter) tell(l *live, reports []mcpReport, warning string) {
	a.mu.Lock()
	reports = slices.DeleteFunc(reports, func(r mcpReport) bool {
		if r.state != mcpToolsLeft {
			return false
		}
		told := slices.Contains(l.toolsLeft, r.server)
		if !told {
			l.toolsLeft = append(l.toolsLeft, r.server)
		}
		return told
	})
	a.mu.Unlock()
	if len(reports) == 0 && warning == "" {
		return
	}
	if len(reports) == 0 {
		a.log.Warn("pi: "+warning, "subAgent", l.sub != nil)
	} else {
		told := make([]string, 0, len(reports))
		for _, r := range reports {
			a.log.Warn("pi: an MCP server needs attention", "server", r.server, "state", string(r.state), "cause", string(r.cause), "subAgent", l.sub != nil)
			told = append(told, r.String())
		}
		warning = strings.Join(told, "; ")
	}
	if l.sub != nil {
		return
	}
	warning = capText("pi: "+warning+".", maxWarningText)
	a.mu.Lock()
	ts := a.turn
	if ts == nil || ts.on != l {
		l.hold(warning)
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	if !ts.warnOpen(warning) {
		a.mu.Lock()
		l.hold(warning)
		a.mu.Unlock()
	}
}

// hold keeps warning for l's next turn, up to maxHeldNotices. a.mu held.
func (l *live) hold(warning string) {
	if len(l.notices) < maxHeldNotices {
		l.notices = append(l.notices, warning)
	}
}

// mcpServerStates logs each configured server's state as the loader's
// status reports it, when it changed: connected with its tools declared,
// or no tool at all, which the notice explains. A server with tools not
// offered is told (tell), since pi's notice names only those it had when
// the process started. Names and counts only.
func (a *Adapter) mcpServerStates(l *live, status string) {
	a.mu.Lock()
	same := l.mcpStatus == status
	l.mcpStatus = status
	a.mu.Unlock()
	if same {
		return
	}
	var st struct {
		Tools map[string]int `json:"tools"`
		Left  map[string]int `json:"left"`
	}
	if json.Unmarshal([]byte(status), &st) != nil {
		a.log.Warn("pi: the MCP loader's status is not one it writes")
		return
	}
	var reports []mcpReport
	for _, server := range a.cfg.MCP.Servers {
		n, left := st.Tools[server], st.Left[server]
		if n == 0 && left == 0 {
			a.log.Warn("pi: MCP server declares no tool to the model: it failed to start, is still connecting or offers none (a notice says which)", "server", server)
			continue
		}
		a.log.Info("pi: MCP server connected", "server", server, "tools", n, "notOffered", left)
		if left > 0 {
			reports = append(reports, mcpReport{server: server, state: mcpToolsLeft})
		}
	}
	a.tell(l, reports, "")
}

// warnOpen tells the turn text as a warning, false when it already ended.
func (ts *turnState) warnOpen(text string) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.finalized {
		return false
	}
	ts.warning(text)
	return true
}
