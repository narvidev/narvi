package identitylink

// Verdict is Decide's answer for one verified email.
type Verdict int

const (
	// VerdictNone means no recent evidence names anyone, and no member
	// holds the address as their primary email. Never guess: Slack and
	// Linear send the link prompt; a first sign-in may create a new user
	// behind the allowlist.
	VerdictNone Verdict = iota
	// VerdictLink means exactly one user's recent evidence names the
	// address, and no OTHER member holds it as their primary email. The
	// only verdict that links automatically.
	VerdictLink
	// VerdictAmbiguous means more than one user's recent evidence names
	// the address. Never guess.
	VerdictAmbiguous
	// VerdictHeld means a member holds the address as their primary email
	// and that member is not among the users the evidence names -- whether
	// the evidence names no one, or names someone else. The holder's
	// address is never linked to anyone but the holder: Slack and Linear
	// send the link prompt, and a first sign-in is refused and audited with
	// the holder, for an admin to force-link.
	VerdictHeld
)

// Decide renders §13.2's auto-link step-2/3/4 verdict for one verified
// email, from two caller-supplied, already-deduplicated sets of user ids:
// matchedUserIDs, the users whose recent first-hand evidence carries the
// email (internal/app/identitylink.MatchUserIDs), and holderUserIDs, every
// member who holds it as their primary email, ignoring case (users.
// primary_email is no evidence on its own, but it is never given away).
//
//   - Some holder is not among matchedUserIDs -> VerdictHeld, naming the
//     first such holder in holderUserIDs' order: another member's address
//     vetoes any match, and a held address with no evidence links no one.
//   - Otherwise exactly one match -> VerdictLink, naming it.
//   - Otherwise more than one -> VerdictAmbiguous; none -> VerdictNone.
//
// No tie-breaking on the multiple-match branch (e.g. "prefer the oldest
// account"): never guess. userIDs are plain, opaque strings (never
// pgtype.UUID) -- mirrors authz.Actor.UserID's own identical
// "adapter-independent, caller converts at the boundary" precedent (§11).
func Decide(matchedUserIDs, holderUserIDs []string) (userID string, verdict Verdict) {
	matched := make(map[string]struct{}, len(matchedUserIDs))
	for _, id := range matchedUserIDs {
		matched[id] = struct{}{}
	}
	for _, holder := range holderUserIDs {
		if _, ok := matched[holder]; !ok {
			return holder, VerdictHeld
		}
	}
	switch len(matchedUserIDs) {
	case 0:
		return "", VerdictNone
	case 1:
		return matchedUserIDs[0], VerdictLink
	default:
		return "", VerdictAmbiguous
	}
}
