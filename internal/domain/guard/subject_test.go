package guard_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/guard"
)

// TestSubject_Valid: a case names its subject -- a pull request with its
// head, a session with no revision -- and nothing else is a case.
func TestSubject_Valid(t *testing.T) {
	t.Parallel()
	const sessionID = "0b3c8f0e-6a4f-4f5e-9d0a-1c2b3d4e5f60"
	for _, tc := range []struct {
		name    string
		subject guard.Subject
		want    guard.Subject
		valid   bool
	}{
		{"a session", guard.SessionSubject(sessionID), guard.Subject{Kind: guard.SubjectSession, Ref: sessionID}, true},
		{"a session with no id", guard.SessionSubject(""), guard.Subject{Kind: guard.SubjectSession}, false},
		{"a session with a revision", guard.Subject{Kind: guard.SubjectSession, Ref: sessionID, Rev: "sha"}, guard.Subject{Kind: guard.SubjectSession, Ref: sessionID, Rev: "sha"}, false},
		{"a pull request at a head", guard.PullRequestSubject("acme/widgets", 7, "sha-1"), guard.Subject{Kind: guard.SubjectPullRequest, Ref: "acme/widgets#7", Rev: "sha-1"}, true},
		{"a pull request with no head", guard.PullRequestSubject("acme/widgets", 7, ""), guard.Subject{Kind: guard.SubjectPullRequest, Ref: "acme/widgets#7"}, false},
		{"no kind", guard.Subject{Ref: sessionID}, guard.Subject{Ref: sessionID}, false},
	} {
		if tc.subject != tc.want {
			t.Errorf("%s: built %+v, want %+v", tc.name, tc.subject, tc.want)
		}
		if got := tc.subject.Valid(); got != tc.valid {
			t.Errorf("%s: Valid() = %v, want %v", tc.name, got, tc.valid)
		}
	}
}
