package guard

import "strconv"

// SubjectKind is what a case is about.
type SubjectKind string

const (
	// SubjectPullRequest is a pull request at one head.
	SubjectPullRequest SubjectKind = "pull_request"
	// SubjectSession is a session, with no revision.
	SubjectSession SubjectKind = "session"
)

// HostCaseGuard is the guard column of a host's own row in the case
// record: the case the host ran, whichever guards it read.
const HostCaseGuard = "*"

// Subject is the case a host evaluates guards in (technical plan §33.6): a
// pull request and its head, or a session. A host that evaluates the same
// subject again evaluates the same case, so each guard is counted once per
// case.
type Subject struct {
	Kind SubjectKind
	// Ref is the pull request, "owner/repo#123", or the session's id.
	Ref string
	// Rev is the pull request's head SHA; empty for a session.
	Rev string
}

// PullRequestSubject is the case of repoFullName's pull request prNumber at
// headSHA.
func PullRequestSubject(repoFullName string, prNumber int, headSHA string) Subject {
	return Subject{Kind: SubjectPullRequest, Ref: repoFullName + "#" + strconv.Itoa(prNumber), Rev: headSHA}
}

// SessionSubject is the case of the session sessionID, its canonical id:
// every turn the session guard decides for it is one case.
func SessionSubject(sessionID string) Subject {
	return Subject{Kind: SubjectSession, Ref: sessionID}
}

// Valid reports whether s names a case: a known kind and a reference, and
// a head for a pull request.
func (s Subject) Valid() bool {
	switch s.Kind {
	case SubjectPullRequest:
		return s.Ref != "" && s.Rev != ""
	case SubjectSession:
		return s.Ref != "" && s.Rev == ""
	default:
		return false
	}
}
