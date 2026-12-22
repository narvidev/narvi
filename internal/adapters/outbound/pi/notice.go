package pi

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
)

// What pi's MCP support tells of the servers (docs/DECISIONS.md "How pi
// is given the agent configuration"). In a Narvi process only pi's MCP
// extension, which Narvi's loader runs (piruntime/extension/mcp.ts), sends
// a notice, an extension_ui_request whose method is notify: once every
// server it started has settled, the servers that failed (with the first
// line of the error) or need a sign-in, and, when the first run waited
// for them in vain, that some are still connecting. The loader reports
// each server's declared tools before every run, under mcpStatusKey.
const (
	// mcpStatusKey is the loader's status key (STATUS_KEY in mcp.ts).
	mcpStatusKey = "narvi.mcp"
	// mcpFixHint ends pi's report of the servers that need attention. A
	// sandbox has no /mcp (mcp.ts), so the session is not told to run it.
	mcpFixHint = "\nRun /mcp to fix."
	// maxHeldNotices bounds the notices a process holds for its next turn.
	maxHeldNotices = 8
)

// uiRecord handles an extension_ui_request of l's that is a notice or
// the MCP loader's status, true when it was one; a dialog is the
// sub-agent channel's (dialogRequest).
func (a *Adapter) uiRecord(l *live, raw json.RawMessage) bool {
	var r struct {
		Method     string  `json:"method"`
		Message    string  `json:"message"`
		NotifyType string  `json:"notifyType"`
		StatusKey  string  `json:"statusKey"`
		StatusText *string `json:"statusText"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return false
	}
	switch {
	case r.Method == "notify":
		a.notice(l, r.Message, r.NotifyType)
		return true
	case r.Method == "setStatus" && r.StatusKey == mcpStatusKey:
		if r.StatusText != nil && l.sub == nil {
			a.mcpServerStates(l, *r.StatusText)
		}
		return true
	}
	return false
}

// notice is one notice of l's: logged with every sandbox secret value
// redacted (piruntime.MCP.Redact), and told the turn running on l, or held
// for the next one l runs when none is, since pi reports a server's
// failure once its servers settled, which may be before the turn that
// started the process is on it, or after that turn ended. A sub-agent's
// process takes its primary's servers, so its notices are logged only.
func (a *Adapter) notice(l *live, message, level string) {
	text := a.cfg.MCP.Redact(message)
	logLevel := slog.LevelInfo
	if level == "warning" || level == "error" {
		logLevel = slog.LevelWarn
	}
	a.log.Log(context.Background(), logLevel, "pi: a notice from pi's MCP support",
		"level", level, "subAgent", l.sub != nil, "text", capText(text, maxWarningText))
	if l.sub != nil {
		return
	}
	warning := "pi: " + capText(strings.TrimSuffix(text, mcpFixHint), maxWarningText)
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
// or none declared, which pi's notice explains. Names and counts only.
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
	}
	if json.Unmarshal([]byte(status), &st) != nil {
		a.log.Warn("pi: the MCP loader's status is not one it writes", "status", capText(status, maxWarningText))
		return
	}
	for _, server := range a.cfg.MCP.Servers {
		if n := st.Tools[server]; n > 0 {
			a.log.Info("pi: MCP server connected", "server", server, "tools", n)
		} else {
			a.log.Warn("pi: MCP server declares no tool to the model: it failed to start, is still connecting or offers none (pi's notice says which)", "server", server)
		}
	}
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
