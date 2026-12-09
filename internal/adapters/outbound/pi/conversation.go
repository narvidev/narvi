package pi

import (
	"regexp"

	"github.com/google/uuid"
)

// Resolution is how a prompt resolved its conversation (decision 12).
type Resolution string

// The resolutions.
const (
	// Created: the prompt named no conversation, and a fresh one began.
	Created Resolution = "created"
	// Resumed: a fresh process opened the named conversation, holding
	// its messages.
	Resumed Resolution = "resumed"
	// NotHeld: the prompt named a conversation this sandbox does not
	// hold, and pi silently began an empty one under its id. A later change
	// reports it and sends nothing (docs/DECISIONS.md); until then the turn runs
	// on the empty conversation, as on OpenCode.
	NotHeld Resolution = "not_held"
	// Live: the prompt continued the live process's own conversation.
	Live Resolution = "live"
)

// resolve is a fresh process's resolution: named is whether the prompt
// named a conversation, messages how many the opened session holds. pi's
// --session-id alone says nothing, since pi creates a session it does not
// have under the id it is given (its stderr alone says so).
func resolve(named bool, messages int) Resolution {
	switch {
	case messages > 0:
		return Resumed
	case named:
		return NotHeld
	default:
		return Created
	}
}

// sessionIDPattern is pi's rule for a session id (piruntime's).
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`)

// conversationID is the session id a prompt runs on: the one it names, or
// a fresh UUID; ok is false for a named id pi would refuse.
func conversationID(named *string) (id string, ok bool) {
	if named == nil || *named == "" {
		return uuid.NewString(), true
	}
	return *named, sessionIDPattern.MatchString(*named)
}
