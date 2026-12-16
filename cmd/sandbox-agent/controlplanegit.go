package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/narvidev/narvi/internal/sandboxagent/githarden"
	"github.com/narvidev/narvi/internal/sandboxagent/reviewtools"
)

// controlPlaneGitURL is the control plane's push endpoint for one session
// repo (technical plan §30.4): <control plane>/sessions/<sid>/git/<name>,
// the URL git pushes to when a push command sets viaControlPlane. Git
// authenticates to it with the gen and the sandbox bearer, which the
// credential helper answers for the control plane's own origin, and never
// with a repository credential. The control plane's base is derived as
// for every other agent-to-control-plane URL (reviewtools.ControlPlaneHTTPBase):
// https, or http for a loopback ws:// control plane only.
func controlPlaneGitURL(controlPlaneWsURL, sessionID, repoName string) (string, error) {
	base, err := reviewtools.ControlPlaneHTTPBase(controlPlaneWsURL)
	if err != nil {
		return "", err
	}
	if sessionID == "" || repoName == "" {
		return "", fmt.Errorf("sandbox-agent: control plane push url needs a session and a repo, got %q and %q", sessionID, repoName)
	}
	return base + "/sessions/" + url.PathEscape(sessionID) + "/git/" + url.PathEscape(repoName), nil
}

// controlPlanePushHardening is what a push to gitURL, a control plane's
// push endpoint, adds to githarden's: nothing, and https only, for an
// https endpoint; plain http allowed, for this invocation alone, when the
// endpoint is a loopback http one -- a local development control plane
// reached over ws:// (reviewtools.ControlPlaneHTTPBase allows http for nothing else).
func controlPlanePushHardening(gitURL string) (args []string, env []string, err error) {
	parsed, err := url.Parse(gitURL)
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox-agent: parse control plane push url: %w", err)
	}
	switch {
	case parsed.Scheme == "https":
		return nil, githarden.Env(nil), nil
	case parsed.Scheme == "http" && reviewtools.IsLoopbackHost(parsed.Host):
		return githarden.LoopbackHTTPArgs(), githarden.EnvAllowingLoopbackHTTP(nil), nil
	default:
		return nil, nil, fmt.Errorf("sandbox-agent: control plane push url %q is neither https nor loopback http", strings.SplitN(gitURL, "/sessions/", 2)[0])
	}
}
