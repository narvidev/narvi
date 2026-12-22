package pi

import (
	"reflect"
	"strings"
	"testing"
)

// TestReadNotice: a notice of pi's is read as the configured servers it
// names, each with a state and a cause of the closed lists, or as one fixed
// text, whatever the rest of it says: an error no form is known for, a
// server not configured, a line of a tool's name.
func TestReadNotice(t *testing.T) {
	const head, tail = "MCP servers need attention:\n", "\nRun /mcp to fix."
	servers := []string{"config", "docs", "web"}
	failed := func(cause mcpCause) []mcpReport { return []mcpReport{{"docs", mcpFailed, cause}} }
	tests := []struct {
		name    string
		message string
		reports []mcpReport
		general string
	}{
		{"a command not found", head + "  docs: failed: spawn /opt/srv --x ENOENT" + tail, failed(causeNoCommand), ""},
		{"a command not executable", head + "  docs: failed: spawn /opt/srv EACCES" + tail, failed(causeNotExecutable), ""},
		{"a command that ended", head + "  docs: failed: MCP connection closed" + tail, failed(causeClosed), ""},
		{"a command that ended while written to", head + "  docs: failed: write EPIPE" + tail, failed(causeClosed), ""},
		{"a connection closed while pi listed its tools", head + "  docs: failed: connection closed during setup" + tail, failed(causeClosed), ""},
		{"no answer in time", head + "  docs: failed: MCP request timed out after 60000ms" + tail, failed(causeTimeout), ""},
		{"no network", head + "  docs: failed: fetch failed" + tail, failed(causeUnreachable), ""},
		{"401 with a header", head + "  docs: failed: MCP server requires authentication" + tail, failed(causeUnauthorized), ""},
		{"401 by status", head + "  docs: failed: MCP HTTP request failed with status 401" + tail, failed(causeUnauthorized), ""},
		{"403 with a body", head + "  docs: failed: MCP HTTP request failed with status 403: key s3cret refused" + tail, failed(causeForbidden), ""},
		{"404", head + "  docs: failed: MCP HTTP request failed with status 404" + tail, failed(causeNotFound), ""},
		{"another 4xx", head + "  docs: failed: MCP HTTP request failed with status 422: s3cret" + tail, failed(causeClientError), ""},
		{"a 5xx", head + "  docs: failed: MCP HTTP request failed with status 503: s3cret" + tail, failed(causeServerError), ""},
		{"a 3xx", head + "  docs: failed: MCP HTTP request failed with status 304" + tail, failed(causeOther), ""},
		{"a status of four digits", head + "  docs: failed: MCP HTTP request failed with status 4031: s3cret" + tail, failed(causeOther), ""},
		{"a version pi does not support", head + "  docs: failed: MCP server selected unsupported protocol version s3cret" + tail, failed(causeVersion), ""},
		{"no version pi supports", head + "  docs: failed: MCP server supports none of this client's protocol versions: s3cret" + tail, failed(causeVersion), ""},
		{"the server's own message", head + "  docs: failed: key s3cret refused" + tail, failed(causeOther), ""},
		{"a known form after the server's own text", head + "  docs: failed: s3cret MCP HTTP request failed with status 403" + tail, failed(causeOther), ""},
		{"an empty error", head + "  docs: failed: " + tail, failed(causeOther), ""},
		{"a sign-in", head + "  docs: needs sign-in" + tail, []mcpReport{{"docs", mcpNeedsSignIn, ""}}, ""},
		{"tools not offered", head + "  docs: s3cret, b only reachable from codemode (parameter names providers reject)" + tail, []mcpReport{{"docs", mcpToolsLeft, ""}}, ""},
		{"several servers", head + "  web: failed: fetch failed\n  docs: needs sign-in" + tail, []mcpReport{{"web", mcpFailed, causeUnreachable}, {"docs", mcpNeedsSignIn, ""}}, ""},
		{"a server named twice", head + "  docs: failed: fetch failed\n  docs: needs sign-in" + tail, failed(causeUnreachable), ""},
		{"a server not configured beside one that is", head + "  s3cret: failed: s3cret\n  docs: needs sign-in" + tail, []mcpReport{{"docs", mcpNeedsSignIn, ""}}, ""},
		{"only a server not configured", head + "  s3cret: failed: s3cret" + tail, nil, noticeUnrecognized},
		{"a state not known", head + "  docs: s3cret" + tail, nil, noticeUnrecognized},
		{"a configuration error, with a server named config", head + "  config: /agent/mcp.json: s3cret" + tail, nil, noticeUnrecognized},
		{"still connecting", "MCP servers are still connecting; their tools become available once connected.", nil, noticeConnecting},
		{"pi's MCP support failing", "MCP failed to load: s3cret", nil, noticeLoadFailed},
		{"tools out of reach", "MCP tools are only reachable from the codemode or tool_search tool, but neither is active; they cannot be called.", nil, ""},
		{"tools out of reach, codemode loaded", "MCP tools are only reachable from the codemode or tool_search tool, but neither is active (autoEnableCodemode is false); they cannot be called.", nil, ""},
		{"another notice", "s3cret", nil, noticeUnrecognized},
		{"an empty notice", "", nil, noticeUnrecognized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reports, general := readNotice(tc.message, servers)
			if !reflect.DeepEqual(reports, tc.reports) || general != tc.general {
				t.Errorf("readNotice = %q, %q; want %q, %q", reports, general, tc.reports, tc.general)
			}
			for _, r := range reports {
				if strings.Contains(r.String(), "s3cret") {
					t.Errorf("%q repeats the notice", r)
				}
			}
		})
	}
}
